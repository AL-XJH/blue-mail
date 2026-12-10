# Blue Mail 项目规范（待确认稿）

> 这份草案将由 `AGENTS.md` 承载，替换从上游带来的那份。确认后我把它落成仓库根的 `AGENTS.md`。

## 项目是什么

- `apps/web`：React 19 + TypeScript + Vite 8 + Tailwind 4 + shadcn/ui + React Query + Tiptap 的邮件客户端。
- `apps/api`：Go 1.27 单二进制 API，只依赖 SQLite。
- `deploy`：Docker / all-in-one 镜像，含 nginx、postfix、dovecot、rspamd、unbound 配置。
- `docs`：API 契约、部署说明、审计记录（`docs/audit/`）。

## 硬性约定

1. 界面语言固定 zh-CN。不新增多语言词条表、不新增语言切换控件；“缺 en / zh-TW”不算缺陷。
2. 不为迁就测试弱化实现。实现有问题改实现，测试跟着真实行为走；禁止把断言改成永远通过。
3. 每次改动都要有可执行验证，并在提交说明里写清验证命令与结果。
4. 不顺手改无关文件；与任务无关的失败要列出具体文件与失败类型，不靠全仓库格式化掩盖。

## 门禁命令（提交前全绿）

前端：`cd apps/web && pnpm install --frozen-lockfile && pnpm run check`
（check = check:shadcn → eslint --max-warnings 0 → prettier --check → tsc -b && vite build）

后端：
```
cd apps/api
gofmt -l .          # 必须无输出
go build ./...
go vet ./...
TZ=UTC go test ./... -count=1
```

镜像：`docker build -f deploy/all-in-one/Dockerfile -t blue-mail:test .` 且容器内 `nginx -t && postfix check && doveconf -n` 通过。

以上与 `.github/workflows/ci.yml` 一致；本地跑不过不要 push。

## 后端安全基线（不许回退）

- 密码：10–128 字节、含字母与数字、拒绝弱口令与“与邮箱 localpart 过于相似”（`apps/api/internal/app/util.go` 的 `validatePasswordStrength`），覆盖注册/改密/管理员重置。
- 敏感凭据未配置加密键时一律 400 拒存；已存值带 `enc:v1:` 前缀。
- 只有管理员可签发 `*` scope 的 API token，普通用户 403。
- 混合收件人按域拆分：本域直投 + 其他域入 `send_queue`；两部分都成功才算成功，任一部分终态失败整封 failed。
- 提交会话在 MAIL / RCPT / DATA 前复查账号禁用、发信权限、邮箱与域状态、口令哈希失效（失效 535、库故障 451）。
- 出站拒绝环回、私网、CGNAT、链路本地、NAT64（`64:ff9b::/96`、`64:ff9b:1::/48`）、6to4/Teredo（`blockedOutboundCIDRs`）。
- 附件文件名清除 C0/C1/DEL 与 bidi 控制字符；落盘路径用 `EvalSymlinks` 复核仍在根内。
- 邮件 HTML 只经 DOMPurify 消毒后进无 `allow-scripts` 的 sandbox iframe。

## 前端约定

- 基础控件用 `apps/web/src/components/ui/*`；业务组件不新增原生 button/input/select/table/dialog。
- 不用 `CardDescription` / `DialogDescription` / `SheetDescription`；没有描述时显式去掉 `aria-describedby`。
- 保持 shadcn 中性风格：不用品牌蓝、渐变、重阴影。
- 文案直接写中文；`uiText()` / `useLanguage` 作为薄封装保留，既有调用点不必清理，新代码不再叠一层翻译。
- 弹窗必须有标题、键盘可操作、焦点受管。

## 测试

- 后端测试统一 `TZ=UTC`；各包 `TestMain` 把 `TMPDIR` 指到私有 0700 目录，不依赖宿主 `/tmp` 属主。
- 缺陷修复带回归测试；无法自动化的，写人工验证步骤与结果。
- `apps/web` 没有 `test` 脚本，不得声称跑过 `pnpm test`。

## 提交与分支

- `main` 稳定线；功能与修复用 `feat/<scope>`、`fix/<scope>`。
- 提交信息 `<类型>: <一句话>`，正文写影响面与验证命令。
- 每次提交可单独 `git revert`，不混入互不相关的改动。

## 已知不做

见 `docs/decisions.md`：DKIM 私钥加密、TOTP secret 明文、共享搜索与服务端分页、忘记密码自助流程。
