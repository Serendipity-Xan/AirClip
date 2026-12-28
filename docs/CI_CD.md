# AirClip CI/CD 说明

本项目使用 GitHub Actions 实现四端（Go Server、Windows 托盘端、macOS Apple Silicon 端、Android Flutter/Kotlin 端）自动化测试与签名发布。

## Workflows 概览

| 文件 | 触发条件 | 核心职责 |
| :--- | :--- | :--- |
| [`.github/workflows/ci.yml`](../.github/workflows/ci.yml) | `push` / `pull_request` 到 `main`，或手动 `workflow_dispatch` | 三端并行静态检查、单测与发布态编译验证（`server-test`、`windows-test`、`android-test`），PR 新提交自动取消过时任务 |
| [`.github/workflows/macos-preview.yml`](../.github/workflows/macos-preview.yml) | PR 涉及 macOS/共用路径，或手动 `workflow_dispatch` | macOS Apple Silicon / Intel 测试、原生 AppKit 检查与预览 DMG 打包验收 |
| [`.github/workflows/release.yml`](../.github/workflows/release.yml) | 推送 `v*` 标签（`v1.8.0` 除外），或手动 `workflow_dispatch` 输入 `tag` | 四端正式构建、Android 正式签名与防 debug 签名校验、macOS DMG 挂载与桌面冒烟校验、生成 `SHA256SUMS.txt` 并自动发布 GitHub Release |

## 发布产物清单

从 v1.8.1 起，正式发布包含以下 6 个文件（严禁包含 `config.json`、`docs/HANDOFF.md`、`*.jks`、`key.properties` 等本地或敏感文件）：

- `airclip-server-linux-amd64`：Linux amd64 静态二进制（`CGO_ENABLED=0` + `-trimpath -ldflags="-s -w"`）
- `airclip-server-linux-arm64`：Linux arm64 静态二进制（`CGO_ENABLED=0` + `-trimpath -ldflags="-s -w"`）
- `AirClip.exe`：Windows amd64 无黑框托盘客户端（`CGO_ENABLED=0` + `-trimpath -ldflags="-s -w -H=windowsgui"`，自动嵌入 `pc-windows/cmd/airclip/rsrc_windows_amd64.syso` 图标）
- `AirClip-macOS-arm64-v<版本>.dmg`：macOS 13+ Apple Silicon 磁盘映像（Ad-hoc 签名，经 `verify-preview.sh --desktop` 校验）
- `AirClip-arm64-v8a.apk`：Android 64 位 ARM 正式签名安装包
- `SHA256SUMS.txt`：全部发布产物的 SHA-256 校验和清单

v1.8.0 使用本地验签的正式包，推送该标签不会触发自动发布。先将上面的文件上传到草稿，下载复核后再公开。不要对该版本手动运行发布工作流，以免覆盖附件。

CI 和自动发布使用 Flutter `3.32.8`。若通过 GitHub Release 手动发布并同时创建标签，标签触发的工作流会保留已发布附件。需要重新构建时可手动运行 `workflow_dispatch`。

## Android 正式签名 GitHub Secrets 配置

`release.yml` 强制要求配置以下 4 个 Repository Secrets（位于仓库 **Settings → Secrets and variables → Actions**），缺少任意一项将直接中止构建，避免静默发布 debug 签名 APK：

| Secret 名称 | 说明 |
| :--- | :--- |
| `AIRCLIP_KEYSTORE_BASE64` | 正式签名 `.jks` 文件的 Base64 编码字符串 |
| `AIRCLIP_KEYSTORE_PASSWORD` | Keystore 密码（`storePassword`） |
| `AIRCLIP_KEY_ALIAS` | 签名密钥别名（`keyAlias`） |
| `AIRCLIP_KEY_PASSWORD` | 签名密钥密码（`keyPassword`） |

### 生成 `AIRCLIP_KEYSTORE_BASE64`

PowerShell (Windows):

```powershell
[Convert]::ToBase64String([IO.File]::ReadAllBytes("airclip-release.jks")) | Set-Clipboard
```

Bash (Linux / macOS):

```bash
base64 -w 0 airclip-release.jks
```

## 触发一次正式发布

```bash
git tag v1.3.0
git push origin v1.3.0
```

也可在 GitHub Actions 页面的 **Release** workflow 中点击 **Run workflow** 并输入以 `v` 开头的标签名（例如 `v1.3.0`；包含 `-` 的标签如 `v1.3.0-rc.1` 会自动标记为 Prerelease）。
