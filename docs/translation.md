# 网站翻译命令使用指南

`kage translate` 把一个已有的 Kage 离线镜像翻译成新的独立镜像。默认目标语言是简体中文，默认只翻译正文。源镜像不会被修改，图片、CSS、字体、链接、HTML 属性和代码等内容会保留。

翻译后的目录仍然是普通 Kage 镜像，可以继续使用 `serve`、`pack` 和 `open`。

## 一条命令：采集并翻译公开站点

`kage translate-site <网址>` 不需要先运行 `clone`；它按阶段完成 **采集**、**翻译**、**发布** 和 **完成**。自动策略会保持站内范围，优先 HTTP，必要时回退浏览器，遵守 `robots.txt` 和 `Crawl-delay` 等待；它不绕过访问控制，也不计算费用、Token、价格或工作负载。

```powershell
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new(
  "", (Read-Host "请输入 DeepSeek API Key" -AsSecureString)
).Password

.\bin\kage.exe translate-site `
  "https://cmake.org/cmake/help/latest/guide/tutorial/index.html" `
  --out ".\cmake-tutorial-zh"
```

默认目标语言是 `zh-CN`，默认模型是 `deepseek-chat`。高级覆盖参数是 `--scope-prefix`、`--max-pages`、`--selector`、`--workers`、`--batch-size`、`--browser-pages` 和 `--crawl-delay`；未覆盖时，采集固定使用 4 个 worker、4 个浏览器页面，翻译固定使用 3 个 worker、每批 20 个片段。`--to`、`--model` 与 `--glossary` 分别覆盖语言、模型和术语表。

公开根目录是 `--out`；以下内容只在本机私有目录，不会被 `serve` 提供或被 `pack` 打包（大小写变体和符号链接别名也一样）：

```text
<out>/.kage/source/       原始采集镜像
<out>/.kage/translated/   翻译暂存、状态和缓存
<out>/.kage/diagnostics/  完整模型响应和内部诊断
```

公开的 `reports/summary.json` 与脱敏的 `reports/errors/` 则有意保留，可随站点打包。公开摘要使用 schema 2：不再包含绝对 `out_dir`，并且任何失败报告引用都只能是经过校验的相对 `reports/errors/...` 路径；它还会列出仅包含名称的显式覆盖项。历史镜像的 `_kage` 本地资源仍是公开资源；不要把它与新的私有 `.kage` 混淆。

中断后运行相同命令可继续。`--retry-failed` 只重新处理上次最终失败页面。站点 profile 只在主机和页面结构仍匹配时复用；失效、缺失或不合法的 profile 会自动忽略并重新学习，避免把旧正文选择应用于新的页面形状。

终端显示浏览器回退、robots 等待、批次缩小、跳过最新页面、完成/取消与最终失败。模型格式失败使用 `model_response_format_invalid` 和以下全部格式子代码；安全时会缩小批次并重试：

| 子代码 | 含义 |
| --- | --- |
| `not_json` | 模型响应不是 JSON。 |
| `json_syntax_error` | JSON 语法无效或包含额外值。 |
| `missing_field` | 缺少必填响应字段。 |
| `item_count_mismatch` | 响应项目数与请求不一致。 |
| `unknown_or_duplicate_id` | 响应 ID 未知或重复。 |
| `empty_translation` | 返回的译文为空。 |
| `protected_marker_mismatch` | 受保护的代码或标记占位符被改变。 |
| `model_refusal` | 模型拒绝提供译文。 |

详细错误只显示安全 URL/相对路径、阶段、代码/子代码、HTTP 状态、响应长度、重试次数、建议及公开报告路径；永不打印 API Key、完整响应或私有诊断路径。

退出码为：`0` 全部完成；`1` 参数、凭据、状态或文件系统致命错误；`2` 命令完成但有部分页面失败；`130` Ctrl-C 取消且断点已保存。

## 1. 准备工作

需要：

- Windows 10 或 Windows 11；
- Chrome 或 Chromium，用于 `kage clone`；
- 一个 DeepSeek API Key，用于 `kage translate`。

在当前 PowerShell 窗口设置 API Key：

```powershell
$env:DEEPSEEK_API_KEY = Read-Host "请输入 DeepSeek API Key"
```

该环境变量只对当前 PowerShell 窗口及其启动的程序有效。关闭窗口后需要重新设置。命令没有 `--api-key` 参数，避免把密钥留在命令历史中。

Kage 只在内存中使用密钥，不会把密钥写入源镜像、输出镜像、配置、缓存、断点状态、报告或日志。

## 2. 先克隆一个小型测试镜像

下面用 GDB 在线手册测试，并限制为最多一页：

```powershell
mkdir .\mirrors -ErrorAction SilentlyContinue
kage clone "https://sourceware.org/gdb/current/onlinedocs/gdb.html" --max-pages 1 --out .\mirrors
```

镜像通常会生成在：

```text
.\mirrors\sourceware.org
```

如果网站输出目录不同，以 `kage clone` 最后显示的实际目录为准。

## 3. 翻译镜像

翻译镜像中的所有 HTML 页面：

```powershell
kage translate .\mirrors\sourceware.org
```

默认输出目录是在源目录名后添加 `-zh-CN`：

```text
.\mirrors\sourceware.org-zh-CN
```

也可以明确指定输出目录：

```powershell
kage translate .\mirrors\sourceware.org --out .\gdb-zh-CN
```

运行过程中只显示实际进度：当前页面、已完成页面数、缓存命中数、实际 API 请求数和失败数。不会估算价格、字符数、Token 数或未来请求数。

## 4. 正文范围

默认参数是：

```text
--scope main
```

软件会依次尝试 `main`、`article`、`role="main"` 等语义区域，再使用保守的正文判断。无法可靠判断正文的页面会记为 `content_scope` 失败，不会猜测后继续翻译。

### 翻译整个可见页面

如果希望翻译 `body` 中的所有可见文本：

```powershell
kage translate .\mirrors\sourceware.org --scope all
```

脚本、样式、代码块、键盘输入、数学公式和 SVG 等保护区域仍然不会交给翻译模型。

### 手动填写 CSS 选择器

知道正文元素时，可以明确指定：

```powershell
kage translate .\mirrors\sourceware.org --selector "div.contents"
```

支持标签、ID、类、后代和直接子元素，例如：

```text
main
#content
div.article
div#content article
main > section
```

第一版不支持属性选择器、伪类、逗号组合或其他复杂 CSS 语法。

## 5. 限制和筛选页面

最多翻译 10 页：

```powershell
kage translate .\mirrors\sourceware.org --max-pages 10
```

只翻译路径匹配的页面：

```powershell
kage translate .\mirrors\sourceware.org --include "**/Sample-Session.html"
```

包含一个目录，同时排除其中一部分：

```powershell
kage translate .\mirrors\sourceware.org `
  --include "gdb/**" `
  --exclude "gdb/drafts/**"
```

`--include` 和 `--exclude` 都可以重复使用，路径使用相对于镜像根目录的 `/` 分隔形式。支持 `*`、`**` 和 `?` 通配符。

## 6. 术语表

JSON 示例：

```json
{
  "breakpoint": "断点",
  "watchpoint": "观察点",
  "inferior": "被调试进程"
}
```

使用方法：

```powershell
kage translate .\mirrors\sourceware.org --glossary .\gdb-terms.json
```

也支持同样键值结构的 `.yaml` 或 `.yml` 文件。术语表内容会发送给翻译服务，但不会写入状态或报告；缓存和配置只记录其摘要。

## 7. 断点恢复与缓存

中断后，使用完全相同的命令重新运行即可：

```powershell
kage translate .\mirrors\sourceware.org --out .\gdb-zh-CN
```

已写入且源文件、翻译配置和输出文件哈希都没有变化的页面会直接跳过。已缓存的文本片段不会再次请求 API。源页面发生变化或输出页面被修改时，只重新处理受影响的页面。

同一个输出目录不能混用不同的目标语言、模型、正文范围、选择器、术语表或提示版本。需要更改这些设置时，请指定新的 `--out` 目录。

翻译元数据位于输出镜像的：

```text
_kage\translate\
├── config.json
├── state.json
├── report.json
└── cache\
```

查看最后一次运行报告：

```powershell
Get-Content .\gdb-zh-CN\_kage\translate\report.json
```

报告只记录选中、成功和失败的页面路径，以及缓存命中、实际 API 请求和取消状态。它不记录源正文、译文、模型原始响应或 API Key。

## 8. 预览和打包

预览翻译后的普通目录：

```powershell
kage serve .\gdb-zh-CN
```

浏览器访问终端显示的本地地址，默认是 `http://127.0.0.1:8800`。

打包为 ZIM：

```powershell
kage pack .\gdb-zh-CN --out .\gdb-zh-CN.zim --language zho
kage open .\gdb-zh-CN.zim
```

也可以打包成单个 Windows 可执行文件：

```powershell
kage pack .\gdb-zh-CN --format binary --out .\gdb-zh-CN.exe
```

## 9. 完整参数

```powershell
kage translate --help
```

主要默认值：

| 参数 | 默认值 | 作用 |
| --- | --- | --- |
| `--to` | `zh-CN` | 目标语言 |
| `--scope` | `main` | 只翻译正文 |
| `--max-pages` | `0` | 不限制页数 |
| `--model` | `deepseek-chat` | DeepSeek 模型 |
| `--batch-size` | `20` | 每次请求最多包含的文本片段数 |
| `--workers` | `3` | 同时处理的页面数 |

退出码：

| 退出码 | 含义 |
| --- | --- |
| `0` | 所有选中页面成功 |
| `1` | 参数、凭据、状态或文件系统等致命错误 |
| `2` | 运行结束，但有页面翻译失败 |
| `130` | 用户按 Ctrl+C 中断，断点状态已保存 |
