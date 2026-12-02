# @albiagent/cli

English | [中文](#中文)

The command-line entry point of Albiagent, a provider-neutral coding agent: a headless kernel plus a GUI panel. Installing it gives you two commands, `albiagent` and `albi`.

```bash
npm install -g @albiagent/cli
albiagent --help     # all usage and options
```

- Started without a prompt, it runs the kernel and prints the address of the GUI panel to open in a browser.
- Given a prompt, it runs once headless and prints the result to stdout.
- API keys are stored encrypted in the user config directory and managed with `albiagent keys` or in the panel. Albiagent never reads keys from environment variables.

Project overview, design constraints and development notes live in the repository: <https://github.com/mzyas/albiagent>.

Early development: interfaces may change at any time.

## License

MIT

---

## 中文

Albiagent 的命令行入口。Albiagent 是一个与厂商无关的编码 Agent：无头内核 + GUI 面板。安装后得到 `albiagent` 和 `albi` 两个命令。

```bash
npm install -g @albiagent/cli
albiagent --help     # 全部用法和参数
```

- 不带提示词启动时，运行内核并打印面板地址，在浏览器里打开即可。
- 带提示词时，无头运行一次，结果输出到 stdout。
- API 密钥加密保存在用户配置目录，用 `albiagent keys` 或在面板里管理。Albiagent 不从环境变量读取密钥。

项目说明、设计约束和开发方式见仓库：<https://github.com/mzyas/albiagent>。

早期开发中，接口可能随时变化。

## 许可证

MIT
