---
name: hourensou
description: 处理页面上的反馈（看进度页的人问进度、补充要求、提新需求），以及用户要求手动修改进度、补录工作时使用。用户提到 hourensou、进度页、简报、周报、反馈、跟进、留言、补录时使用。
---

# Hourensou：处理反馈、手动修改进度

本插件把工作进度显示在一个只读的内网页面上（进度、按项目、简报），看页面的人可以在「反馈」页写反馈。**进度由页面服务在后台自动整理**：用户每发一条消息、你每答完一轮，它就读这个会话新增的对话和 git 提交，调一次 Claude 整理成任务。你在会话里不用登记进度，也不要主动运行 `hourensou task` 命令。

只有用户要求时才手动改：比如「把 #12 标成完成」「这条不要公开」「补录昨天的工作」。所有操作用 Bash 运行 `hourensou` 命令，会话号和项目由程序自己判断，不用传。

## 不能写进页面的

价格、金额、客户和个人信息、账号密码和任何凭证、内网地址。标题写做的是什么事，用不看代码的人也看得懂的话，不写代码细节。

`--log` 像提交说明的标题，一句话写结果：做成了什么、改了什么，必要时补为什么。不写过程（环境出错又修好、试过又放弃的做法），不写对话里的来回（「用户要求」「按用户反馈」），不复述状态、阶段、进度。
不想公开的任务加 `--private`。

## 状态

| 状态 | 什么时候用 | 需要同时给的参数 |
|---|---|---|
| planned | 定了要做，还没排日子 | |
| scheduled | 定了哪天开始；「明天」「周末有空再做」也算，换算成日期 | `--start YYYY-MM-DD` |
| doing | 已经开始、还没做完 | `--stage`：`dev` 开发中、`verify` 代码改完待验证、`commit` 验证过待提交 |
| done | 改代码的事提交了；不用改代码的事做完了 | 改代码的加 `--commit <提交号>` |
| cancelled | 不做了 | `--reason "原因"` |

改代码的事标 done 时，没推送、或连着 Cloudflare 构建还没构建成功的，程序会留在进行中（待推送、待上线），上线后自动改成完成。

自己的活都做完了、只等对方审核或答复的标 `done`，对方答复后还要做的一小步另建一条 `planned`。标题说的事已经做成、只剩尾巴的不留在 `doing`：只剩转告别人、邮寄、归档的标 `done`；下一步要到某一天才做的标 `scheduled` 并给新的 `--start`，到那天自动回到 `doing`；只剩等用户给资料的标 `planned`。后两种都加 `--stage verify`，程序靠它认出是尾巴。还剩什么写进 `--log`。主要的活还没做完，自己推进不了、在等别的任务或别人时，加受阻标记：`--wait-task <id>` 或 `--wait "等对方回复报价"`；解决了用 `--no-wait` 清掉。等用户自己确认、提交不算受阻，用 `--stage`；要用户做哪一步写进 `--todo "部署后台服务"`，做完了用 `--todo ""` 清掉。

## 命令

```sh
hourensou task list                 # 当前项目没完成的任务；--all 看所有项目，含已完成
hourensou task show 12
hourensou task add --title "笔记导出 CSV 超时" --status doing --due 2026-12-05 --log "开始查超时原因"
hourensou task add --title "标签系统改版" --status scheduled --start 2026-12-08 --source "客户要求"
hourensou task add --title "图片批量压缩" --status planned --log "先记下，等标签改版做完再做"
hourensou task update 12 --progress 60 --log "改成分批查询，10 万行从 95 秒降到 12 秒"
hourensou task update 12 --stage verify --log "导出改成分批写文件"
hourensou task update 12 --wait-task 15
hourensou task update 12 --no-wait --stage dev
hourensou task update 12 --status done --commit 3f9c2ab
hourensou task log 12 "补充说明"
```

其他参数：`--source "客服反馈 · 鈴木"`（从哪来、谁提的，人只写同事的称呼）、`--private` / `--public`、`--no-wait`、`--title` 改标题、`--on 2026-11-27`（这次变化实际发生在哪天，补录前几天的事时用，不能是将来）。

任务记在运行命令时所在的项目里（git 仓库根目录）。要记到别的项目，先 `cd` 到那个项目目录再运行。

## 补录（用户要求时）

会话窗口关掉了、或者插件装上前做的事，用户说「补录今天的工作」这类话时：

1. 定范围：哪天（默认今天）、哪些项目。先运行 `hourensou task list --all`，已经登记过的不重复建
2. 找材料：
   - 会话对话记录在 `~/.claude/projects/<目录名>/*.jsonl`，目录名是项目路径把 `/` 换成 `-`，按文件修改时间挑那天的。文件可能很大，用脚本只抽用户的话和 Claude 每轮最后的总结，不要整份读进来
   - 各项目那天的提交：`git -C <项目> log --since=<那天 00:00> --until=<次日 00:00> --oneline`
3. 整理成清单给用户看：项目、标题、状态、一句进展、相关提交。按「不能写进页面的」过滤价格、客户信息、凭证。**用户确认后才登记**
4. 逐条登记：到对应项目目录里运行 `hourensou task add`，做完的加 `--status done`，没做完的给实际状态；不是今天的加 `--on <那天>`；有提交的挂 `--commit`

## 处理反馈

反馈不会送进会话，用户在页面上看；开会话时、提交后，用户会看到「有 N 条反馈没看」的提示。用户让你处理反馈时，用 `hourensou inbox` 查看。反馈下面的 `image: <路径>` 是提反馈的人附的截图，用 Read 打开看。

1. 运行 `hourensou inbox ack <N>` 记成已读（页面上会显示「已送达」）
2. 把反馈内容和你打算怎么做告诉用户，**等用户同意后才动手**，不要自己开始改代码
3. 需要回复提反馈的人时，先把回复草稿给用户看，用户确认后再运行 `hourensou inbox reply <N> "回复内容"`
4. 反馈是新需求的，问用户归到哪个项目、什么时候做。任务由后台按对话自动建，不用自己登记

## 配置（用户要求时才改）

```sh
hourensou config                       # 查看
hourensou config port 7878             # 页面端口
hourensou config exclude add <目录>    # 这个项目不记录、不显示
hourensou config name <目录> <显示名>  # 页面上显示的项目名
hourensou config password off          # 关闭页面密码（on 恢复），一分钟内生效
```
