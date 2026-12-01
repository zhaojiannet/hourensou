---
name: h
description: Hourensou 短命令：当前项目不记录或恢复记录，某个任务不公开或恢复公开
argument-hint: "[off | on | hide <任务号> | show <任务号>]"
disable-model-invocation: true
allowed-tools: Bash(hourensou *)
---

用户输入了 `/h $ARGUMENTS`。在会话的工作目录里，按参数运行对应的命令，然后用一句中文告诉用户结果，不做别的事：

| 参数 | 运行 | 告诉用户 |
|---|---|---|
| `off` | `hourensou config exclude add .` | 这个项目以后不记录，页面上也不显示 |
| `on` | `hourensou config exclude remove .` | 这个项目恢复记录 |
| `hide <任务号>` | `hourensou task update <任务号> --private` | 这个任务不公开了 |
| `show <任务号>` | `hourensou task update <任务号> --public` | 这个任务恢复显示 |
| 不带参数 | `hourensou config` 和 `hourensou task list` | 当前项目是否在排除列表里、有几个没完成的任务，再列出上面四种用法 |

参数不是上面这几种时，不运行任何命令，只列出用法。命令报错时把错误原文告诉用户。
