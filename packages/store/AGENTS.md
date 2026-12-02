# @albiagent/store

会话与 Artifact 持久化：把对话树与超长工具产物存到磁盘，下次接着聊。只依赖 `@albiagent/core`（类型和 `Session`），只用 Node 内置模块。公开 API 从 `src/index.ts` 导出。

## 模块

| 文件               | 内容                                                                                                                              |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| `src/store.ts`     | `SessionStore`：`load`（输出活跃分支 `messages` 与完整 `tree`）、`list`、`latest`、`delete`，以及 `record` / `resume`             |
| `src/recording.ts` | `Recording`：订阅 `Session.onHistoryEvent`，把 `message` / `compaction` / `clear` / `branch` 只追加写盘，排队执行并支持 `flush()` |
| `src/format.ts`    | 文件格式（v1 兼容、v2 树记录：`message` / `compaction` / `clear` / `branch`）、id 规则、结构校验、标题生成、`StoreError`          |
| `src/artifacts.ts` | `FileArtifactStore`：懒建目录、原子写 `<id>.blob` + `<id>.meta.json`、分段文本切片与 ID 校验                                      |
| `src/files.ts`     | 私有目录和原子写入的小工具                                                                                                        |

## 磁盘上的样子

每个会话两个文件，在宿主传入的目录里（与 `artifacts/` 同级、放在用户配置目录下，永远不在工作区里）：

- `<id>.jsonl`：**真相**。只追加。第一行是头（id、创建时间、工作区、格式版本），之后每行一条记录（消息、压缩、清空或分支切换）。字段以 `format.ts` 为准。
- `<id>.json`：缓存（标题、provider、model、活跃分支消息数、更新时间），让 `list` 不用读完整对话。丢了或坏了会从 `.jsonl` 重建，所以不是不变量的一部分。

## 不变量（改动时别破坏）

- **只追加，绝不改写旧行**。压缩、清空和分叉都以追加新记录（`compaction` / `clear` / `branch`）写入 `.jsonl`；录制器只靠 `Session.onHistoryEvent` 听变更。读盘必须同时兼容 `v: 1` 旧会话与 `v: 2` 树状会话。
- **没有消息就不建文件**。启动后直接退出不会留下空会话；`FileArtifactStore` 也只在首次 `put` 时懒建目录。
- **写盘失败不能打断对话**。`Recording` 只通过 `onError` 报告，继续接受之后的消息；`Session` 本身也会吞掉监听器抛出的异常。
- **id 会变成文件名，而且来自命令行或模型**：`isValidId` 拒绝路径分隔符、前导点和结尾点（Windows 会吞掉）、以及 Windows 设备名（`CON.jsonl` 会打开控制台）。任何接受 session id 或 artifact id 的入口都要先过 `assertValidId`，而且要在 `try` 之前，否则会被当成"读不了"吞掉。
- **从磁盘读回的东西不可信**：每条记录和消息都用 `parseRecord` / `isMessage` 校验结构再交给模型 provider；坏行跳过并计数（`skipped`），不是整个会话失败。头不对（缺失、id 与文件名不符、`v < 1`）才算损坏，版本比当前新就报 `unsupported`。`StoreError` 的消息不引用文件内容。
- **接着写之前先补换行**：被崩溃截断的最后一行没有换行，`resume` 的第一次追加会先补上，否则新消息会接在残缺行后面丢掉。
- **会话与 Artifact 含源码和命令输出**：目录 `0700`、文件 `0600`（POSIX），放在用户配置目录而不是工作区。
- 没有跨进程锁：两个进程同时往同一个会话写会交错。一个进程里同一个会话只能有一个录制器：server 的 `SessionManager` 保证这一点（同一个 id 并发 `open` 只会恢复一次）。

## 恢复的流程

`store.load(id)` → `new Session({ history: loaded.messages, tree: loaded.tree, … })`（内核从活跃分支重建 `snapshot()` 的事件，见 core 的 `eventsFromHistory`）→ `store.resume(session, loaded.meta)`。provider 和 model 的选择由调用方（CLI / `SessionManager`）决定。

## 测试

`test/*.test.mjs`：`node --test`，导入 `../dist/`，先 `pnpm build`。用 `ScriptedProvider` 和 `mkdtemp` 临时目录，不碰用户目录。覆盖 v1 兼容读取、v2 树状压缩/清空/分支续写、崩溃截断、损坏文件、id 校验、列表和缓存重建、写盘失败以及 `FileArtifactStore`。
