# Docker Release 构建与回滚

[发布工作流](../.github/workflows/docker.yml) 在推送匹配 `v*` 的 tag 时运行。

1. `checks` 用 Node 26、pnpm 12.29.0 安装 Web 工作区依赖，在 `apps/web` 执行 `check:shadcn`、`node --test scripts/*.test.mjs` 和 Web 构建。在 `apps/api` 执行 `go test ./...`，另用 sudo 验证 maintenancehost。
2. 校验 tag，依次去掉前缀 `v`、`.`、`-` 得到版本号，保留字 `buildcache` 不可作为版本号。
3. 从仓库根目录用 [一体化 Dockerfile](../deploy/all-in-one/Dockerfile) 构建 `linux/amd64` 和 `linux/arm64`。传入 `VITE_APP_VERSION` 和 `VITE_RELEASE_URL`，关闭 provenance，向 `ghcr.io/<小写仓库所有者>/<小写仓库名>` 发布原 tag、版本号、`latest`、`sha-<短提交号>` 四种标签。
4. 镜像发布成功后创建或更新 GitHub Release，标为 latest。

## 构建与缓存

- API 构建阶段使用 `$BUILDPLATFORM` 的 Go，通过 `TARGETOS` / `TARGETARCH`
  交叉编译 server 和 backup，`CGO_ENABLED=0` 保持不变。运行镜像仍使用目标架构。
- Web 构建阶段使用宿主架构的 Node，静态资源可以供两种架构共用。
- 目标架构的 Debian trixie-slim 阶段仍需执行包安装、编译带 FTS5 的 SQLite 等命令。
- GHCR 的 `:buildcache` 保存中间层，供不同发布 tag 复用。
- Go 模块保留在依赖层中；registry 缓存不会保存 `RUN --mount=type=cache`
  的内容。源码变化时可以复用依赖层，但全新的 runner 仍可能需要重新编译 Go 包。

首次运行需要填充缓存，不保证达到热缓存耗时。`mode=max` 会保存构建源码等
中间层，因此该方案面向本公开仓库；不可向构建上下文添加凭据或私有邮件数据。
不要把 `:buildcache` 用作运行镜像，也不要在仍需加速发布时清理该标签。

## 发布验证

在有 Docker Engine 的环境中，先运行不推送镜像的验证：

```bash
docker buildx build --platform linux/amd64,linux/arm64 --file deploy/all-in-one/Dockerfile --output type=cacheonly .
```

builder 需有两种架构的原生节点或可用的模拟环境。工作流没有单独安装 QEMU。
发布后使用 `docker buildx imagetools inspect ghcr.io/al-xjh/blue-mail:v1.1.52` 核对两种架构。
分别在 AMD64、ARM64 环境启动合成测试配置，检查 API readiness 和前端加载。
比较 Actions 的构建日志、缓存命中和 `Build and push` 耗时，不能只依据总时长
判断优化效果。

## 回滚

修复构建问题后用新 tag 发布，保留已发布 tag。运行环境回滚前核对数据库迁移和配置兼容性。
兼容时将镜像固定到上一已验证版本并重建服务。若旧版本无法读取新库，先在隔离目录用升级前的[冷备](../deploy/README.md)验证整套恢复，确认切换期间的新增邮件如何保留。
