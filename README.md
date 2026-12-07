<p align="center"><img src="assets/logo.svg" alt="hourensou logo: a terminal prompt followed by three progress bars" width="112"></p>

# hourensou: automatic progress board and weekly reports for Claude Code

**The work is done. Nobody knows.**

Claude Code helps you get more done, but all of it happens in your terminal. Other people can't see it, so they ask. A few days later, you can't quite say what you did either.

hourensou reads your conversations with Claude and turns them into tasks, progress and a weekly report on a web page. **You fill in nothing.** Send the link to anyone you want to keep posted.

[中文](README.zh.md) · [日本語](README.ja.md)

<p align="center"><img src="assets/board.en.png" alt="Automatic progress board for Claude Code: tasks in progress, blocked, scheduled and done" width="860"></p>

<p align="center"><sub>Sample data.</sub></p>

## From a conversation to a card

You talk to Claude as usual:

> **You:** Exporting a big notebook times out. Take a look, I need it by Wednesday.
>
> **Claude:** It was loading every note into memory at once. It now reads them in batches, and 10,000 notes export in 12 seconds. Very large notebooks still need testing.

The board now has this, with nothing more from you:

> **Export large notebooks without timing out** · In progress · 70% · Due 12-09

Open it to see the progress: "A 10,000-note export now finishes in 12 seconds". It records results, not file and function names, so people who don't read code can follow it.

## The problems it solves

### "We had a board. Nobody updated it after two weeks."

Anything you have to stop and fill in gets dropped. hourensou reads the session files in the background and updates after you send a message and after Claude answers. It doesn't ask Claude to log tasks while working, so your conversation stays on the work.

### "Every Friday I dig through my history to write a report."

The weekly report is always ready: what was finished, what is in progress and what is stuck, across all your projects. One click copies it as text.

<p align="center"><img src="assets/week.en.png" alt="Automatic weekly report from Claude Code sessions: done, in progress and blocked, with a copy button" width="860"></p>

### "I worked all day and have no commits to show."

Research, comparing options, writing, settling on a plan: git shows none of it, and neither does a report generated from commits. hourensou looks at the conversation, so this work counts. It also works in folders with no code and no git.

### "It was done, but it never went live."

Claude saying "done" doesn't mean anyone can use it. For code changes, hourensou checks that the commits were pushed and, if you connect Cloudflare, that the build succeeded. Until then the task stays at *to push* or *to release*, so a forgotten push is easy to spot.

### "People keep asking for updates, and requests get lost in chat."

Whoever is waiting opens the page and sees how far it is, what it is waiting for and when it is due. If the date has moved, that shows too.

If they have something to say, they write it on the page. When you have time, tell Claude "check the feedback". It shows you what it plans to do and say, and starts only after you agree.

<p align="center"><img src="assets/feedback.en.png" alt="Feedback on a task, marked as replied, with the reply shown below it" width="620"></p>

### "What if it records something wrong?"

Fix it once on the page. hourensou remembers the correction and uses it to judge similar cases. Open tasks are also checked every day against recent conversations and commits.

### "Some things are not for others to see."

Hide a whole project, and it is neither recorded nor sent to a model. You can also hide single tasks. The data is stored on your own computer, and there is no hourensou server.

## Compared with other ways

| | No manual updates | Shows work without commits | Others can look directly | Others can respond |
|---|---|---|---|---|
| Task board | No | If you write it down | Yes | Yes |
| Report generated from git | Run it each time | No | After you send it | No |
| Claude Code session dashboard | Yes | Shows the sessions | Mostly for yourself | Mostly no |
| **hourensou** | **Yes** | **Yes** | **Yes** | **Yes** |

**Not a good fit** if you need to assign work to several people, track hours, write daily reports, send reports automatically, or open the page to people outside your network. Each person runs their own page, and others can see it while that computer is on. For anyone outside the network, copy the weekly report and send it as text.

## Install

```sh
claude plugin marketplace add zhaojiannet/hourensou
claude plugin install hourensou@hourensou
```

Start a new Claude Code session, then open <http://localhost:7878>. The first run downloads the program for your system from this repository's Releases and checks it against the published SHA-256 sums.

You need the Claude Code command line and git, on macOS or Linux (arm64 or amd64). It is developed and used on macOS; the Linux builds have had much less use.

Only conversations that happen after installation are recorded.

**Language:** the page itself is available in English, Chinese and Japanese, but tasks and updates are written in Simplified Chinese. To read them in English or Japanese, turn on **Translate content** in the settings. It is off by default because it uses extra Claude quota.

## Everyday use

Use **Share** on the page to get the address for others on your network. Settings appear only when you open the page on your own machine: project names, hidden projects, models, languages, port.

In a Claude Code session:

| Command | What it does |
|---|---|
| `/h` | Show whether this project is recorded, and its open tasks |
| `/h off`, `/h on` | Stop or resume recording this project |
| `/h hide 12`, `/h show 12` | Hide task 12 from the page, or show it again |

You can also just tell Claude: "check the feedback", or "mark task 12 as done".

Optional: log in to `gh` to include pushes recorded on GitHub, such as those made from another computer, and to Cloudflare's `cf` to follow builds. The settings page shows the steps.

## What it reads, sends and shows

Read this before installing it on a work machine.

- **Reads:** Claude Code's session files on your machine: your messages, Claude's replies, the names of changed files and the git commands that write. It also reads commits in those repositories.
- **Sends:** that text goes to Claude through your own `claude` command, to be turned into tasks. This uses your Claude plan or API credit. There is no hourensou server.
- **Stores:** everything stays in the plugin's data directory on your machine, including the IP address and browser of people who open the page.
- **Shows:** **without a password, anyone on your network can open the page.** Set one with `/plugin configure` in Claude Code. The page uses plain HTTP, so keep it on a network you trust and off the public internet.

The model is told to leave out amounts of money and customer names, but it can miss some. Hide the projects that must stay private: sessions started in a hidden project are neither recorded nor sent. If you discuss it in a session of another project, that conversation is still processed.

You can pause automatic recording in the settings.

## Uninstall

```sh
claude plugin uninstall hourensou    # add --keep-data to keep your records
claude plugin marketplace remove hourensou
```

## Build from source

Needs Docker. The script builds for macOS on Apple silicon.

```sh
./scripts/build.sh
./scripts/test.sh
```

## The name

Hō-ren-sō (報連相) is a Japanese workplace habit: report (報告), inform (連絡), consult (相談). It sounds the same as the word for spinach.

In the logo, `>` is your Claude Code session. The three bars are the tasks that come out of it: done, in progress, blocked.

## License

[GPL-3.0](LICENSE)

hourensou is an independent project, not affiliated with or endorsed by Anthropic.
