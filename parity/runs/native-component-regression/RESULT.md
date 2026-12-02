# Go 组件回归

固定提交 `93af75672e5b5d076af488bd6fae7742bdc47ce3` 共有 53 个 Go 包。普通回归已完成 51 个，竞态回归已完成 50 个。下表汇总两种模式都已完成的 50 个包。23 个包有测试，另外 27 个包由 Go 成功加载并报告没有测试文件。与主线提交 `9b277472` 对比，Go 生产代码一致。`runtime` 的普通回归单独列在下方。[逐包结果和跳过的测试名](results.json)

| 每种模式的结果 | 普通 | 竞态 |
| --- | ---: | ---: |
| 有测试的包 | 23 | 23 |
| 没有测试的包 | 27 | 27 |
| 顶层测试 | 347 | 347 |
| 通过的叶子用例 | 2,663 | 2,663 |
| 跳过的在线 RPC 叶子用例 | 17 | 17 |

每个包的普通和竞态运行逐项核对了测试名称、开始记录和结束状态。分批运行的包还核对了顶层测试清单、包退出状态和批次间是否重叠。叶子用例指没有任何下级测试的用例。子测试名本身也可能含有斜杠。独立按完整名称前缀复算，逐包计数和摘要均一致。逐包摘要按测试名排序，将每行的名称、制表符、`pass` 或 `skip` 和换行符一起计算 SHA-256。两种模式的全部结果一致。

其中 CLI 的 35 个顶层测试共通过 78 个叶子用例，覆盖生成项目、启动索引器和独立查询服务等流程。`filter` 通过 935 个叶子用例，`indexing` 通过 381 个，`rpc` 通过 242 个。17 个离线跳过项均属于 `TestUpstreamLiveProviderPolicies`。在另外的在线验收中，Swell 的成功用例已经通过，16 条厂商限制断言仍待通过。[Swell 节点实测](../native-swell-archive/RESULT.md) · [服务商验证](../provider-policy-assertions/RESULT.md)

## runtime 普通回归

按固定提交的顶层测试清单逐项核对，132 个测试均以通过结束。789 个叶子用例全部通过，零跳过。逐批核对了包退出状态及用例的开始和结束记录，按完整用例名重新计算了叶子结果的 SHA-256。与前表合计，普通模式已通过 3,452 个叶子用例，跳过 17 个在线用例。竞态模式已通过 2,663 个，跳过相同的 17 个在线用例。[runtime 结果与摘要](runtime-ordinary.json)

历史同步的参考测试在 PostgreSQL 和 PGlite 上分别通过 23 条内存模式用例、17 条索引模式用例。此前从符号链接路径检出时，参考程序拒绝了结果目录。改用同一检出的物理路径后，首轮 PGlite 子进程被系统终止。保留原先的失败记录、释放编译缓存占用后，两个数据库的完整重跑通过了全部 80 次对照。[符号链接工作区的复验方法](../native-symlink-sync-tests/RESULT.md)

普通回归还剩 `historical` 和 `store`，竞态回归还剩 `historical`、`runtime` 和 `store`。

上述计数对应固定提交。后续主线新增的跨链 ABI 回调用例已单独通过普通和竞态测试，其结果可在单项报告中查看。[跨链 ABI 回调](../native-cross-chain-abi-replay/RESULT.md)

在已经准备夹具的物理检出目录运行以下命令可以复验 `runtime` 的普通回归。

```bash
node tools/go-tests.mjs --package=./runtime
```

## 运行与重试

使用 Go 1.25.11、Anvil 1.8.5、独立的 PostgreSQL 14.24 测试实例和 PGlite 0.2.13。表中统计最终完整运行的结果。此前 `rpc`、`indexing` 和 CLI 有批次失败或中断，保留失败记录后，对受影响的测试重新执行并核对了所有子用例。之前一次 CLI 竞态运行在编译独立查询服务时遇到写入服务超时。原提交上该组五个用例随后通过，主线又修正了测试中回填暂停和编译之间的依赖，修正后的用例也分别通过了普通和竞态验证。[独立服务启动复验](../native-managed-graphql/RESULT.md#standalone-readiness-during-a-slow-reader-build)

要在完成夹具准备的检出中复验本记录，使用仓库验证流程要求的临时测试数据库、归档、Anvil 和 PGlite，并按逐包结果选择包。以下命令适用于 Bash。[夹具与验证流程](../../../tools/verify.sh) · [Go 测试运行器](../../../tools/go-tests.mjs)

```bash
mapfile -t packages < <(python3 -c 'import json; print("\n".join("--package=./" + p for p in json.load(open("parity/runs/native-component-regression/results.json"))["packages"]))')
node tools/go-tests.mjs "${packages[@]}"
node tools/go-tests.mjs --race "${packages[@]}"
```
