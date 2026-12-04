# Github-Mirror

Github-Mirror 是一个 GitHub 下载反向代理。把完整的 GitHub URL 放在镜像域名后即可下载。服务支持 GET、HEAD、Range 和条件请求，每次实时回源并流式转发。上游重定向由服务端处理，每一跳都校验目标。所有响应都以附件形式返回（保留上游文件名），并带 `nosniff` 和沙箱 CSP，浏览器不会把上游内容当作镜像站的网页渲染或执行。

## 使用

- Raw 文件 `https://mirror.example.com/https://raw.githubusercontent.com/owner/repo/main/file.txt`
- Release 资产 `https://mirror.example.com/https://github.com/owner/repo/releases/download/v1.0.0/app.zip`
- 最新 Release 资产 `https://mirror.example.com/https://github.com/owner/repo/releases/latest/download/app.zip`
- 源码归档 `https://mirror.example.com/https://github.com/owner/repo/archive/refs/heads/main.tar.gz`
- Blob 链接 `https://mirror.example.com/https://github.com/owner/repo/blob/main/file.txt`，回源时自动改写为 raw

兼容 `http://host/…`、`https:/host/…` 和 `host/…`，回源统一使用 HTTPS。端口可省略或写成 `443`。

| 上游主机 | 允许的路径 |
| --- | --- |
| `github.com` | 仓库的 `/raw/…`、`/blob/<ref>/<path>`、`/releases/download/<tag>/<asset>`、`/releases/latest/download/<asset>` 和 `/archive/…` 下的 `.zip`、`.tar.gz` 源码归档 |
| `raw.githubusercontent.com` | `/<owner>/<repo>/<ref>/<path>`，至少四段 |
| `codeload.github.com` | `/<owner>/<repo>/(zip\|tar.gz\|legacy.zip\|legacy.tar.gz)/…` |
| `release-assets.githubusercontent.com` | 任意路径 |
| `objects.githubusercontent.com` | 任意路径 |

## 安装

以下命令以 root 执行；非 root 用户先运行 `sudo -i` 切换到 root。

### 1. 安装 CA 证书与 curl

程序校验上游 HTTPS 依赖系统 CA 证书；缺失时服务日志会提示安装 `ca-certificates`。

| 发行版 | 安装命令 |
| --- | --- |
| Debian / Ubuntu | `apt-get update && apt-get install -y ca-certificates curl` |
| RHEL / CentOS / Rocky / AlmaLinux / Fedora | `dnf install -y ca-certificates curl`（旧版本用 `yum`） |
| Arch Linux | `pacman -S --needed ca-certificates curl` |
| openSUSE | `zypper install -y ca-certificates curl` |
| Alpine | `apk add --no-cache ca-certificates curl` |

### 2. 下载并校验二进制

两种包均为 Linux 静态二进制（amd64、arm64），适用于 glibc 发行版和 Alpine（musl）。命令用 `&&` 串联，下载或校验失败时不会继续安装。

```sh
tag=v0.1.0  # 换成 Releases 页面上的版本
arch=$(uname -m | sed 's/^x86_64$/amd64/; s/^aarch64$/arm64/')
base=https://github.com/CareyChi/Github-Mirror/releases/download/$tag
curl -fLO "$base/github-mirror-linux-$arch.tar.gz" &&
  curl -fLO "$base/SHA256SUMS" &&
  grep " github-mirror-linux-$arch.tar.gz\$" SHA256SUMS | sha256sum -c - &&
  tar -xzf "github-mirror-linux-$arch.tar.gz" &&
  install -m 0755 github-mirror /usr/local/bin/github-mirror &&
  github-mirror -version
```

### 3. 安装服务

服务文件与二进制同版本，按标签从仓库获取：

```sh
raw=https://raw.githubusercontent.com/CareyChi/Github-Mirror/$tag/deploy
```

systemd 发行版（Debian、Ubuntu、RHEL 系、Fedora、Arch、openSUSE 等）：

```sh
curl -fL -o /etc/systemd/system/github-mirror.service "$raw/github-mirror.service" &&
  systemctl daemon-reload &&
  systemctl enable --now github-mirror
```

Alpine（OpenRC）：

```sh
apk add --no-cache openrc &&
  addgroup -S github-mirror &&
  adduser -S -D -H -s /sbin/nologin -G github-mirror github-mirror &&
  curl -fL -o /etc/init.d/github-mirror "$raw/github-mirror.initd" &&
  chmod 0755 /etc/init.d/github-mirror &&
  echo 'LISTEN=127.0.0.1:8080' > /etc/conf.d/github-mirror &&
  rc-update add github-mirror default &&
  rc-service github-mirror start
```

Alpine 的服务日志在 `/var/log/github-mirror.log`；systemd 发行版用 `journalctl -u github-mirror` 查看。

直接运行时默认监听 `:8080`，可用环境变量 `LISTEN` 或参数 `-listen` 修改。两种服务文件默认只监听 `127.0.0.1:8080`，由前端反代对外提供 HTTPS。

## HTTPS 反代

程序提供 HTTP，由 Caddy 或 Nginx 终止 HTTPS。

```caddyfile
mirror.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Nginx 配置示例使用 `merge_slashes off;` 保留 URL 中的 `https://`。在部署时将证书路径指向实际文件。

```nginx
server {
    listen 443 ssl;
    server_name mirror.example.com;
    ssl_certificate /path/to/fullchain.pem;
    ssl_certificate_key /path/to/privkey.pem;
    merge_slashes off;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_buffering off;
    }
}
```

## 检查与发版

本地使用 Go 1.24.13 运行 `gofmt -l .`、`go vet ./...` 和 `go test ./...`。PR 在 CI 中执行检查和两个架构的构建验收。推送到 `main` 时，CI 以最近发布的版本为基线，在 Go 源码、模块文件、`VERSION` 或 `deploy/` 有改动时发布开发版，并保留最新一个开发版。

正式版在 `main` 分支手动运行 CI 发布，版本取自 `VERSION`，必须高于所有已发布的正式版。正式版标签形如 `v0.1.0`，开发版标签形如 `v0.1.1+1a2b3c4d`。CI 验收两个架构的二进制并校验草稿资产后，公开压缩包和 `SHA256SUMS`。
