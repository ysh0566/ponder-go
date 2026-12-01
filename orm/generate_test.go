package orm

import (
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/schema"
)

func TestGenerateModels(t *testing.T) {
	model := schema.Schema{Tables: []schema.Table{{Name: "account", Columns: []schema.Column{{Name: "address", Type: "hex", Primary: true}, {Name: "balance", Type: "bigint", NotNull: true}}}}}
	source, e := GenerateModels("models", model)
	if e != nil {
		t.Fatal(e)
	}
	for _, fragment := range []string{"type AccountKey struct", "func NewAccountInsert(v0 string, v1 big.Int)", "type AccountUpdate struct", "Balance orm.Change[big.Int]", "var Account = orm.Define[AccountKey, AccountInsert, AccountUpdate, AccountRow]"} {
		if !strings.Contains(string(source), fragment) {
			t.Fatalf("missing public typed API %q", fragment)
		}
	}
	update := string(source[strings.Index(string(source), "type AccountUpdate struct"):])
	update = update[:strings.Index(update, "}")]
	if strings.Contains(update, "Address") {
		t.Fatal("primary key exposed in update type")
	}
}

func TestMatrixCodegen(t *testing.T) {
	model := schema.Schema{Tables: []schema.Table{{Name: "reading", Columns: []schema.Column{
		{Name: "id", Type: "integer", Primary: true},
		{Name: "samples", Type: "integer[][]"},
		{Name: "labels", Type: "text[][][]", GoCodec: &schema.GoColumnCodec{Type: "Label", Name: "LabelCodec"}},
	}}}}
	plain, err := GenerateStructs("models", model)
	if err != nil {
		t.Fatal(err)
	}
	typed, err := GenerateModels("models", model)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		source []byte
		want   string
	}{
		{plain, "[][]int64"}, {plain, "[][][]*Label"}, {typed, "orm.ArrayColumnCodec(orm.ArrayColumnCodec(orm.ArrayColumnCodec(LabelCodec)))"},
	} {
		if !strings.Contains(string(tc.source), tc.want) {
			t.Errorf("missing %s", tc.want)
		}
	}
}
