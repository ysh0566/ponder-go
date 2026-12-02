# Go 组件回归

固定提交 `93af75672e5b5d076af488bd6fae7742bdc47ce3` 共有 53 个 Go 包。普通模式已执行全部 53 个包。两种模式的通过数均计入修正 PostgreSQL 控制连接池断言后的重跑结果。竞态模式已完成 52 个包，还剩 `historical`。其中 27 个包由 Go 成功加载并报告没有测试文件。与测试修正提交 `54a9beea` 对比，Go 生产代码一致。后续新增或变更的测试另有单项验证。[固定提交上两种模式均通过的 51 个包](results.json) · [历史同步包的普通回归](historical-ordinary.json) · [存储包普通回归](store-ordinary.json) · [存储包竞态回归](store-race.json)

| 每种模式的结果 | 普通 | 竞态 |
| --- | ---: | ---: |
| 有测试的包 | 26 | 25 |
| 没有测试的包 | 27 | 27 |
| 顶层测试 | 959 | 756 |
| 通过的叶子用例 | 5,831 | 4,872 |
| 跳过的在线 RPC 叶子用例 | 17 | 17 |

每次已完成的运行均逐项核对了测试名称、开始记录和结束状态。分批运行的包还核对了顶层测试清单、包退出状态和批次间是否重叠。叶子用例指没有任何下级测试的用例。子测试名本身也可能含有斜杠。独立按完整名称前缀复算，逐包计数和摘要均一致。逐包摘要按测试名排序，将每行的名称、制表符、`pass` 或 `skip` 和换行符一起计算 SHA-256。已完成两种模式的 52 个包，其对应的叶子用例名称与结果一致。

其中 CLI 的 35 个顶层测试共通过 78 个叶子用例，覆盖生成项目、启动索引器和独立查询服务等流程。`filter` 通过 935 个叶子用例，`indexing` 通过 381 个，`rpc` 通过 242 个。17 个离线跳过项均属于 `TestUpstreamLiveProviderPolicies`。在另外的在线验收中，Swell 的成功用例已经通过，16 条厂商限制断言仍待通过。[Swell 节点实测](../native-swell-archive/RESULT.md) · [服务商验证](../provider-policy-assertions/RESULT.md)

## runtime 普通与竞态回归

按固定提交的清单核对，每种模式均通过 132 个顶层测试、789 个叶子用例，零跳过。逐批复核了包退出状态，以及每条用例的开始和结束记录。两种模式中每个叶子用例的完整名称和结果一致，独立复算的 SHA-256 也相同。[两种模式的逐包摘要](results.json) · [首次完成的普通回归](runtime-ordinary.json)

历史同步的参考测试在 PostgreSQL 和 PGlite 上分别通过 23 条内存模式用例、17 条索引模式用例。此前从符号链接路径检出时，参考程序拒绝了结果目录。改用同一检出的物理路径后，首轮 PGlite 子进程被系统终止。保留原先的失败记录、释放编译缓存占用后，两个数据库的完整重跑通过了全部 80 次对照。[符号链接工作区的复验方法](../native-symlink-sync-tests/RESULT.md)

本节的 runtime 计数对应固定提交。后续主线新增的跨链 ABI 回调用例已单独通过普通和竞态测试，其结果可在单项报告中查看。[跨链 ABI 回调](../native-cross-chain-abi-replay/RESULT.md)

在已经准备夹具的物理检出目录运行以下命令可以复验 `runtime` 的两种模式。

```bash
node tools/go-tests.mjs --package=./runtime
node tools/go-tests.mjs --race --package=./runtime
```

## historical 普通回归

按固定提交的清单，普通回归通过了全部 203 个顶层测试、959 个叶子用例，零跳过。逐批复核 Go 测试事件，每个测试均恰好开始、通过一次，每个批次均正常退出。独立复算的叶子测试名及状态摘要与逐包统计一致。`batchEventsSha256` 按清单顺序，将每个顶层测试名、空格、该批次解压后的事件流 SHA-256 和换行符一起计算 SHA-256。[普通回归摘要](historical-ordinary.json)

## store 普通与竞态回归

固定提交的普通和竞态回归各执行全部 277 个顶层测试。每种模式均有 1,414 个叶子用例通过，6 个失败。批次提交的五种故障时点均在检查控制连接时失败。另一个失败出现在初始化提交成功后读回的场景。原断言要求所有权检查使用业务连接池，生产代码已为所有权检查及心跳设置独立控制连接池。[连接池的建立](../../../store/independent_storage.go) · [原始失败名称与摘要](store-ordinary.json)

修正后的两个故障测试核对了独立控制池、固定会话和九个锁。在提交 `54a9beea` 上，目录损坏测试也核对具体的错误原因。将读回结果替换为连接中断时，新的断言按预期失败。两个改动文件中的全部测试和连接池角色测试共 6 组、51 个叶子用例，在普通和竞态模式下均通过。测试中将所有权检查改回业务池时，新断言按预期失败。按原清单核对每条用例的名称、开始和结束记录，用已复验的组更新结果后共 1,420 个叶子用例通过。重跑过程中曾有 PGlite 子进程被系统终止。逐组压缩保留的测试库，并将目录损坏的 14 个数据库场景分开运行后，逐项核对了最终结果。原始失败保留在基线摘要中。[逐组复验与 SHA-256](store-ordinary.json)

备好夹具后，可在物理检出目录执行 `node tools/go-tests.mjs --package=./store` 或 `node tools/go-tests.mjs --package=./historical`。已分别从原始 Go 事件复算两种模式的开始记录、叶子名称、结果和批次摘要。普通和竞态的原清单结果相同，计入相同断言修正后的结果也相同。两个后端的 14 个目录损坏场景在每种模式下均记录了预期的 28 条错误，覆盖读取控制状态和重新打开数据库。[逐批竞态摘要](store-race.json)

## 运行与重试

使用 Go 1.25.11、Anvil 1.8.5、独立的 PostgreSQL 14.24 测试实例和 PGlite 0.2.13。表中统计最终完整运行的结果。此前 `rpc`、`indexing` 和 CLI 有批次失败或中断，保留失败记录后，对受影响的测试重新执行并核对了所有子用例。之前一次 CLI 竞态运行在编译独立查询服务时遇到写入服务超时。原提交上该组五个用例随后通过，主线又修正了测试中回填暂停和编译之间的依赖，修正后的用例也分别通过了普通和竞态验证。[独立服务启动复验](../native-managed-graphql/RESULT.md#standalone-readiness-during-a-slow-reader-build)

固定提交的 `store` 包也已单独完成同步存储参考测试。普通与竞态模式在每个数据库上各通过 38 条原始用例和 9 次 Go 类型检查程序执行。其中一次竞态运行在类型检查期间与 PGlite 断开连接，保留记录并释放编译缓存占用后，在新建的测试库中重跑通过。相应结果已计入存储包的整包竞态回归。

要在完成夹具准备的检出中复验本记录，使用仓库验证流程要求的临时测试数据库、归档、Anvil 和 PGlite，并按逐包结果选择包。以下命令适用于 Bash。[夹具与验证流程](../../../tools/verify.sh) · [Go 测试运行器](../../../tools/go-tests.mjs)

```bash
mapfile -t packages < <(python3 -c 'import json; print("\n".join("--package=./" + p for p in json.load(open("parity/runs/native-component-regression/results.json"))["packages"]))')
node tools/go-tests.mjs "${packages[@]}"
node tools/go-tests.mjs --race "${packages[@]}"
```
