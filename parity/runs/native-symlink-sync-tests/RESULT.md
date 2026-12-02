# 从符号链接路径运行同步回归

此处的三组回归验证 Go 的历史同步、实时追块和同步缓存。Go 为每次运行创建独立的结果目录。Go 从符号链接进入工作区时会保留该路径，Node 按模块所在的物理路径检查目录归属。先前把 Go 的绝对路径传给 Node，会在原始断言执行前触发这项检查。现在 Go 传递相对于检出根目录的路径，两端读写同一个目录。

| 每个数据库、每种运行模式 | 固定上游用例 | Go 侧核对项 |
| --- | ---: | --- |
| 历史同步，内存模式 | 23 | 区间请求、返回结果和 6 次类型检查程序的执行结果 |
| 历史同步，索引模式 | 17 | 区间请求、返回结果和 6 次类型检查程序的执行结果 |
| 实时同步 | 30 | 按 30 个原始用例逐项核对原始断言及 Go 实时回调结果 |
| 同步存储 | 38 | 按 38 个原始用例逐项核对实际存储调用，并执行 9 次类型检查程序 |

在含符号链接的检出目录中，用 Go 1.25.11、Anvil 1.8.5、PostgreSQL 14.24 和 PGlite 0.2.13 完成了普通与竞态两轮运行。每一轮都有 108 条原始用例在两个数据库上通过，共 216 次对照、42 次已编译 Go 程序执行，零跳过。逐组复核原始用例结果和 Go 用例 ID，两轮一致。固定发布基线也从物理检出路径完成了历史同步的普通与竞态两轮对照。

对三个原始驱动分别传入结果目录以外的路径、已经存在结果的目录，以及旧测试传入的符号链接绝对路径。三类输入均触发原有检查，已有结果的内容保持完整。两处 Go 测试包均通过 `go vet`。

复验时将固定的 `ponder-upstream` 和 `ponder-go` 放在同一父目录。先按仓库验证脚本准备原始夹具、编译后的类型检查程序、Anvil 和两个数据库。PostgreSQL 使用测试专用的本机实例，监听 53398 端口。以下命令在 Bash 中从已准备好的 `ponder-go` 根目录运行。[准备步骤](../../../tools/verify.sh)

```bash
workspace_parent=$(cd .. && pwd -P)
alias_parent=$(mktemp -d)
ln -s "$workspace_parent" "$alias_parent/workspace"
cd -L "$alias_parent/workspace/ponder-go"
tests='^(TestUpstreamSourceHistorical|TestUpstreamSourceRealtime|TestUpstreamSourceSyncStore)$'
go test -p 1 -count=1 -timeout=1h -run "$tests" ./runtime ./store
go test -race -p 1 -count=1 -timeout=1h -run "$tests" ./runtime ./store
```
