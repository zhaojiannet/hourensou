package web

// 模板里重复用到的 class。Tailwind 构建时会扫描这个文件，类名必须写全，不能拼接。
var classes = map[string]string{
	"seg": "flex rounded-lg bg-zinc-950/5 p-0.5 dark:bg-white/10",
	// 用「·」隔开、会折行的一行：每项开头带点，整行左移一个点宽、由外层 overflow-hidden 裁掉，
	// 每行第一项的点落在裁掉的部分里，折行后既不会有点挂在行尾，也不会有行以点开头
	"sepRow":  "-ml-4 flex flex-wrap items-center gap-y-1",
	"sepItem": "flex items-center before:w-4 before:shrink-0 before:text-center before:content-['·'_/_'']",
	"segA": "rounded-md px-3 py-1 whitespace-nowrap text-zinc-600 hover:text-zinc-950 aria-[current=page]:bg-white aria-[current=page]:font-medium " +
		"aria-[current=page]:text-zinc-950 aria-[current=page]:shadow-xs dark:text-zinc-400 dark:hover:text-white " +
		"dark:aria-[current=page]:bg-zinc-700 dark:aria-[current=page]:text-white",
	"panel": "rounded-lg bg-white shadow-xs ring-1 ring-zinc-950/5 dark:bg-zinc-900 dark:ring-white/10",
	"muted": "text-zinc-500 dark:text-zinc-400",
	// subhead 是各页区块标题，比正文大一档：正文在手机上 16、电脑上 14，它跟着是 18、16
	"subhead": "text-lg/7 font-semibold sm:text-base/7",
	// body 是正文字号，区块标题行里的附注用它，不跟着标题放大
	"body":      "text-base/6 sm:text-sm/6",
	"title":     "font-semibold hover:text-blue-600 dark:hover:text-blue-400",
	"late":      "font-medium text-red-600 dark:text-red-400",
	"dark":      "font-medium text-zinc-950 dark:text-white",
	"small":     "text-sm/5 sm:text-xs/5",
	"inline":    "underline decoration-zinc-300 underline-offset-2 hover:decoration-zinc-950 dark:decoration-zinc-600 dark:hover:decoration-white",
	"iconMuted": "text-zinc-400 dark:text-zinc-500",
	"field":     "rounded-md bg-white px-3 py-1.5 ring-1 ring-zinc-950/10 outline-hidden placeholder:text-zinc-500 focus:ring-2 focus:ring-blue-600 dark:bg-white/5 dark:ring-white/15 dark:placeholder:text-zinc-400",
	"divide":    "divide-y divide-zinc-950/5 dark:divide-white/5",
	"line":      "border-zinc-950/5 dark:border-white/10",
	"waitLine":  "text-zinc-700 dark:text-zinc-300",
	"replyBox":  "rounded-md bg-zinc-950/[0.03] px-3 py-2 dark:bg-white/5",
	// noteOk、noteErr 是表单提交后的成功、出错提示框
	"noteOk":  "rounded-md bg-green-50 px-3 py-2 text-green-800 ring-1 ring-green-600/20 dark:bg-green-500/10 dark:text-green-300 dark:ring-green-400/20",
	"noteErr": "rounded-md bg-red-50 px-3 py-2 text-red-700 ring-1 ring-red-600/20 dark:bg-red-500/10 dark:text-red-300 dark:ring-red-400/20",
	// actions 是表单底部的按钮栏，按钮靠右
	"actions": "flex items-center justify-end gap-3 border-t border-zinc-950/5 pt-5 dark:border-white/10",
	"primary": "cursor-pointer rounded-md bg-blue-600 font-medium whitespace-nowrap text-white hover:bg-blue-700",
	"secondary": "cursor-pointer rounded-md px-2.5 py-1 font-medium whitespace-nowrap text-blue-600 ring-1 ring-zinc-950/10 hover:bg-zinc-50 " +
		"dark:text-blue-400 dark:ring-white/15 dark:hover:bg-white/5",
	"iconBtn": "flex cursor-pointer items-center justify-center rounded-md text-zinc-500 hover:bg-zinc-950/5 hover:text-zinc-950 " +
		"dark:text-zinc-400 dark:hover:bg-white/10 dark:hover:text-white",
	// 浏览器支持锚点定位时贴在问号按钮下方，不支持时按 popover 的默认样式显示在窗口正中
	"pop": "w-80 max-w-[calc(100vw-2rem)] rounded-lg border-0 bg-white p-4 text-zinc-700 shadow-lg ring-1 ring-zinc-950/10 " +
		"dark:bg-zinc-900 dark:text-zinc-300 dark:ring-white/10 supports-[position-area:bottom]:inset-auto supports-[position-area:bottom]:m-0 " +
		"supports-[position-area:bottom]:mt-2 supports-[position-area:bottom]:[position-area:bottom_span-right] " +
		"supports-[position-area:bottom]:[position-try-fallbacks:flip-block,flip-inline]",
	"code": "rounded-sm bg-zinc-950/5 px-1 py-0.5 font-mono whitespace-nowrap text-zinc-950 dark:bg-white/10 dark:text-white",
	"danger": "cursor-pointer rounded-md px-2.5 py-1 font-medium whitespace-nowrap text-red-600 ring-1 ring-zinc-950/10 hover:bg-red-50 " +
		"dark:text-red-400 dark:ring-white/15 dark:hover:bg-red-500/10",
	"tag":      "inline-flex max-w-full items-center rounded-md px-1.5 py-0.5 text-sm/5 font-medium whitespace-nowrap sm:text-xs/5",
	"tagPlain": "bg-zinc-600/10 text-zinc-700 dark:bg-white/5 dark:text-zinc-400",
}

// 状态标签的底色和字色，色相跟状态圆点一致
var tagClasses = map[string]string{
	"doing": "bg-blue-500/15 text-blue-700 dark:text-blue-400",
	"wait":  "bg-amber-400/20 text-amber-800 dark:bg-amber-400/10 dark:text-amber-400",
	"sched": "bg-zinc-600/10 text-zinc-700 dark:bg-white/5 dark:text-zinc-400",
	"plan":  "bg-zinc-600/10 text-zinc-700 dark:bg-white/5 dark:text-zinc-400",
	"plain": "bg-zinc-600/10 text-zinc-700 dark:bg-white/5 dark:text-zinc-400",
	"done":  "bg-green-500/15 text-green-800 dark:bg-green-500/10 dark:text-green-400",
	"late":  "bg-red-500/15 text-red-700 dark:bg-red-500/10 dark:text-red-400",
}

var dotClasses = map[string]string{
	"doing": "bg-blue-600 dark:bg-blue-400",
	"wait":  "bg-amber-500",
	"sched": "bg-zinc-500 dark:bg-zinc-400",
	"plan":  "border border-zinc-400 dark:border-zinc-500",
	"done":  "bg-green-600 dark:bg-green-500",
}

// 进度条颜色跟状态圆点、超期红字同一套：填充、底槽
var barClasses = map[string][2]string{
	"doing": {"bg-blue-600 dark:bg-blue-400", "bg-blue-600/15 dark:bg-blue-400/20"},
	"wait":  {"bg-amber-500 dark:bg-amber-400", "bg-amber-500/20 dark:bg-amber-400/20"},
	"late":  {"bg-red-600 dark:bg-red-500", "bg-red-600/15 dark:bg-red-500/20"},
	"done":  {"bg-green-600 dark:bg-green-500", "bg-green-600/15 dark:bg-green-500/20"},
}

func cls(name string) string { return classes[name] }

func dotClass(kind string) string { return dotClasses[kind] }

func tagClass(kind string) string { return tagClasses[kind] }

func barFill(tone string) string { return barClasses[tone][0] }

func barTrack(tone string) string { return barClasses[tone][1] }
