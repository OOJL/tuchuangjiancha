# Image Link Checker 1.0.0

Windows x64 本地图链检查器。解压后双击 ImageLinkChecker.exe；默认浏览器自动打开操作页面。无需 Python、Node.js 或其他运行环境。关闭程序窗口或点击「退出软件」即可停止。

## 使用方法

1. 粘贴任意公共 HTTP(S) 图链，每行一条；支持分类 + 图链、六位 Catbox ID、分类 + ID（中文前缀或空格分隔）。也可导入 TXT 或将文本文件拖到输入区。裸 ID 默认补全为 `.png`，可以选择其他后缀。完整 URL 不改后缀。
2. 点击开始检查。相同 URL 只请求一次，但保留不同分类的映射。每批最多 10000 个唯一 URL，默认 2 并发，最多 5，初始请求间隔 250ms。
3. 通过筛选、复制按钮或 CSV/TXT 导出查看结果。可停止、继续剩余检查或手动复查异常。

## 结果含义

- 正常：HEAD 响应为 HTTP 2xx、Content-Type 为 image/*，且未明确返回零字节；表示服务器声明该链接提供图片。
- 失效：HTTP 404 或 410。
- 待复查：HTTP 403/429、超时、DNS/TLS 错误、服务器不支持 HEAD、非图片响应等。

只发送 HEAD 请求，不下载图片正文；无法验证图片内容是否可完整解码。不会上传图片，不需要 Userhash。不自动重试限流；请稍后手动复查。程序直接连接远端服务，不使用浏览器扩展代理或系统 HTTP 代理配置；系统级 VPN 仍可影响连接。为安全起见，仅接受公共 HTTP(S) 标准端口，不访问私有地址或要求登录的资源。

结果仅保留于当前页面，请在退出前导出。网络检测请求会把相应 URL 发给其服务器。程序不包含任何用户图片或账户信息。

## 构建及测试

需要 Go 1.23 或更新版本。运行 `go test ./...`，再在 Windows 执行 `go build -trimpath -o ImageLinkChecker.exe .`。Linux/macOS 交叉编译：`GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o ImageLinkChecker.exe .`。
