package runtime

import (
	"context"
	"fmt"
	"sync"

	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

// PublishViewsOnReady wraps a Go indexer so its first successful catch-up
// publishes a query namespace before the application reports ready.
func PublishViewsOnReady(indexer ApplicationIndexer, db *store.Store, namespace string) (ApplicationIndexer, error) {
	if indexer == nil || db == nil || db.Backend == nil {
		return nil, fmt.Errorf("publishing query views requires an indexer and a store")
	}
	if err := schema.ValidatePublishedNamespace(db.Namespace, namespace); err != nil {
		return nil, err
	}
	return &publishingIndexer{indexer: indexer, db: db, namespace: namespace}, nil
}

type publishingIndexer struct {
	indexer   ApplicationIndexer
	db        *store.Store
	namespace string
}

func (p *publishingIndexer) RunIndexing(ctx context.Context, ready func(bool)) error {
	_, err := p.RunIndexingWithResult(ctx, ready)
	return err
}

func (p *publishingIndexer) RunIndexingWithResult(ctx context.Context, ready func(bool)) (bool, error) {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var published bool
	var publishErr error
	report := func(caughtUp bool) {
		mu.Lock()
		defer mu.Unlock()
		if run.Err() != nil {
			ready(false)
			return
		}
		if caughtUp && !published {
			publishErr = store.PublishViews(run, p.db.Backend, p.db.Namespace, p.namespace)
			if publishErr != nil {
				ready(false)
				cancel()
				return
			}
			published = true
		}
		ready(caughtUp)
	}
	caughtUp, err := runApplicationIndexer(run, p.indexer, report)
	if err == nil && run.Err() == nil {
		report(caughtUp)
	}
	mu.Lock()
	defer mu.Unlock()
	if publishErr != nil {
		return false, fmt.Errorf("publish query views in %s: %w", p.namespace, publishErr)
	}
	return caughtUp && err == nil && run.Err() == nil, err
}
