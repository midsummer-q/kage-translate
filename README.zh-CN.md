# Kage Translate

[English](README.md) | [简体中文](README.zh-CN.md)

Kage Translate 是一个命令行工具。它使用 Chrome 渲染网站，将网站保存为不含脚本的离线镜像，再通过 DeepSeek 翻译镜像，同时保留 HTML 结构、链接、代码、样式、图片和其他资源。

本项目基于 [tamnd/kage](https://github.com/tamnd/kage) 开发，保留了 Kage 的离线镜像、预览和打包功能，并增加了一套支持断点续传的网站翻译工作流。

## 为什么使用 Kage Translate？

直接通过浏览器保存现代网站，得到的副本经常不完整，或者仍然依赖 JavaScript 和远程资源。Kage 会先在真实浏览器中渲染页面，截取最终 DOM，删除脚本和事件处理器，下载支持的资源，并重写链接以便离线浏览。

Kage Translate 在本地镜像上继续处理。它通过 DeepSeek API 翻译选中的文本，并写入独立的翻译镜像，不修改原始下载内容。翻译状态和缓存可以保留进度；任务中断后继续运行时，不必重新翻译所有已完成页面。

## 功能特点

- 使用无头 Chrome 或 Chromium 渲染页面后再保存。
- 删除离线副本中的 JavaScript 和事件处理器。
- 本地化 CSS、图片、字体和其他支持的资源。
- 使用 DeepSeek 翻译成简体中文或其他目标语言。
- 保留 HTML 结构、URL、代码块、命令和资源文件。
- 可以只翻译检测到的正文，也可以翻译整个页面。
- 使用可重复的包含和排除规则选择页面。
- 自动正文检测不准确时，可以提供 CSS 选择器。
- 支持 JSON 或 YAML 术语表。
- 支持抓取和翻译任务断点续传。
- 复用翻译缓存，减少重复 API 请求。
- 可以预览或打包生成的离线镜像。

## 环境要求

- 从源码构建需要 Go 1.26.5 或更高版本。
- `kage clone` 需要 Chrome 或 Chromium。
- `kage translate` 需要 DeepSeek API Key。

本仓库目前还没有发布自己的 Release 压缩包或包管理器软件包，请暂时从源码构建。

## 从源码构建

```powershell
git clone https://github.com/midsummer-q/kage-translate.git
cd kage-translate
go build -o bin/kage.exe ./cmd/kage
```

在 macOS 或 Linux 上构建 `bin/kage`：

```bash
go build -o bin/kage ./cmd/kage
```

本项目保留了原有命令接口，因此可执行文件仍然叫作 `kage`。

## 一条命令翻译网站

`translate-site` 会自动采集、翻译并发布一个可离线浏览的公开镜像。它自动限制采集范围，优先使用 HTTP；页面需要渲染时回退到浏览器；模型返回格式不合格时会缩小批次后重试。

```powershell
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new(
  "", (Read-Host "请输入 DeepSeek API Key" -AsSecureString)
).Password

.\bin\kage.exe translate-site `
  "https://cmake.org/cmake/help/latest/guide/tutorial/index.html" `
  --out ".\cmake-tutorial-zh"
```

`--out` 下的文件是可发布内容；源镜像、翻译暂存区、站点配置、缓存和完整模型响应只保存在 `--out/.kage/` 私有目录。`serve` 与 `pack` 不会提供或打包该目录；`reports/errors/` 是刻意保留的公开、脱敏失败报告。用相同命令可断点继续；`--retry-failed` 只重试上次失败页面。终端只显示安全的页面路径、阶段、代码/子代码、HTTP 状态、重试次数和公开报告路径，不显示 Key、完整响应或私有诊断路径。

高级覆盖参数为 `--scope-prefix`、`--max-pages`、`--selector`、`--workers`、`--batch-size`、`--browser-pages` 与 `--crawl-delay`。不覆盖时，采集使用 4 个 worker 和 4 个浏览器页面；翻译使用 3 个 worker、每批 20 个片段。命令遵守 robots 规则和等待时间，不绕过访问控制，也不会生成费用或工作负载估算。

## 快速开始

下面的 PowerShell 示例会抓取一个文档网站，通过隐藏输入读取 API Key，将镜像翻译成简体中文，然后启动本地预览服务器：

```powershell
./bin/kage.exe clone "https://example.com/docs/" --out "./mirrors"
$env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new("", (Read-Host "DeepSeek API Key" -AsSecureString)).Password
./bin/kage.exe translate "./mirrors/example.com" --out "./translated/example.com-zh-CN"
./bin/kage.exe serve "./translated/example.com-zh-CN"
```

在浏览器中打开 `http://127.0.0.1:8800`。翻译完成后，从当前 PowerShell 进程中删除 API Key：

```powershell
Remove-Item Env:DEEPSEEK_API_KEY
```

## 命令

| 命令 | 说明 |
| --- | --- |
| `kage clone <url>` | 渲染网站并保存为可浏览、无脚本的离线镜像。 |
| `kage translate <mirror-dir>` | 翻译已有镜像，并写入独立的输出目录。 |
| `kage translate-site <url>` | 采集、翻译并发布独立的中文静态站点。 |
| `kage serve [dir]` | 通过本地 HTTP 服务器预览镜像。 |
| `kage pack <mirror-dir>` | 将镜像打包成 ZIM 文件或独立查看器。 |
| `kage open <file.zim>` | 提供打包后的 ZIM 文件供离线阅读。 |
| `kage parquet` | 在 ZIM 文件和 Parquet 数据集之间转换。 |
| `kage completion` | 生成命令行自动补全脚本。 |

使用 `kage <command> --help` 查看完整参数列表。

## 抓取参数

常用的 `kage clone` 参数：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-o, --out` | 系统数据目录 | 输出根目录；镜像保存在 `<out>/<host>/` 下。 |
| `--scope-prefix` | 空 | 只跟随路径以指定前缀开头的页面。 |
| `-p, --max-pages` | `0` | 最多抓取的页面数；`0` 表示不限制。 |
| `-d, --max-depth` | `0` | 链接跟随深度；`0` 表示不限制。 |
| `--exclude` | 空 | 跳过匹配的路径前缀；可以重复使用。 |
| `--workers` | `4` | 同时运行的页面渲染任务数。 |
| `--browser-pages` | `4` | Chrome 页面池大小。 |
| `--refresh` | `false` | 重新渲染已有镜像中的页面以更新内容。 |
| `-f, --force` | `false` | 删除已有主机镜像并重新开始。 |

示例：只抓取一个文档区域，最多处理 100 个页面：

```powershell
./bin/kage.exe clone "https://example.com/docs/" `
  --out "./mirrors" `
  --scope-prefix "/docs/" `
  --max-pages 100 `
  --workers 4 `
  --browser-pages 4
```

`kage clone` 默认遵守 `robots.txt`。抓取公共网站时，请使用适度的并发数量。

## 翻译参数

`kage translate` 默认翻译成简体中文，并且只翻译检测到的正文。

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-o, --out` | `<mirror-dir>-zh-CN` | 独立翻译镜像的输出目录。 |
| `--to` | `zh-CN` | 目标语言，例如 `zh-CN` 或 `ja-JP`。 |
| `--scope` | `main` | `main` 只翻译检测到的正文；`all` 翻译整个页面。 |
| `--selector` | 空 | 自动检测不合适时，用 CSS 选择器指定正文区域。 |
| `--include` | 空 | 只翻译匹配的镜像相对路径；可以重复使用。 |
| `--exclude` | 空 | 跳过匹配的镜像相对路径；可以重复使用。 |
| `--max-pages` | `0` | 最多翻译的已选页面数；`0` 表示不限制。 |
| `--glossary` | 空 | JSON 或 YAML 术语表路径。 |
| `--model` | `deepseek-chat` | DeepSeek 模型名称。 |
| `--workers` | `3` | 同时处理的页面数。 |
| `--batch-size` | `20` | 每次 API 请求最多包含的文本片段数。 |

文档和文章能够被正确识别正文时，使用默认的 `--scope main`。如果导航、图注和其他页面文字也需要翻译，使用 `--scope all`。如果自动检测选错了区域，可以传入 `--selector "main"` 或 `--selector "#content"` 这样的 CSS 选择器。

## 只翻译指定页面

重复使用 `--include`，可以只翻译指定的镜像相对路径：

```powershell
./bin/kage.exe translate "./mirrors/example.com" `
  --out "./translated/example.com-zh-CN" `
  --scope all `
  --include "docs/introduction.html" `
  --include "docs/getting-started.html" `
  --workers 3 `
  --batch-size 20
```

`--include` 的值是源镜像内部的相对路径，不是原始网页 URL。也可以用相同方式重复使用 `--exclude`，排除匹配的路径。

## 断点续传与输出文件

翻译不会修改源镜像。输出目录是一个完整且独立的镜像，其中包含复制的资源和翻译后的 HTML。

进度、配置、报告和缓存保存在 `<output>/_kage/translate/` 下。如果运行中断，使用相同输出目录再次执行同一条命令即可继续。源内容、翻译输出和翻译配置仍然有效的页面会被跳过；未完成或失败的页面会重试，可以复用的文本译文会从缓存读取。

更改目标语言、模型、翻译范围、CSS 选择器或术语表等翻译语义时，请使用新的输出目录。

## API Key 安全

`kage translate` 只从 `DEEPSEEK_API_KEY` 环境变量读取密钥。程序不会主动把密钥写入配置、缓存、状态、报告或日志。

- 不要把真实密钥粘贴到会提交到 Git 的命令中。
- 不要把密钥写入 README、截图、Issue 或终端历史示例。
- 建议使用前面 PowerShell 示例中的隐藏输入方式。
- 使用完成后删除环境变量。
- 密钥一旦暴露，请立即撤销并重新生成。

## 详细文档

完整的 Windows 使用流程、页面过滤、CSS 选择器、术语表格式、断点续传、报告和故障排查，请参阅 [docs/translation.md](docs/translation.md)。

## 上游项目与许可证

Kage Translate 衍生自 Duc-Tam Nguyen 创建的 [Kage](https://github.com/tamnd/kage)。原项目提供网站渲染、脚本清理、资源本地化、预览和打包基础；本项目在其基础上增加了 DeepSeek 翻译流程，以及相关的断点续传、页面过滤、术语表、缓存和报告功能。

本仓库保留上游项目的 [MIT License](LICENSE) 和版权声明。Kage Translate 是独立的衍生项目，不是上游 Kage 项目的官方发行版本。
