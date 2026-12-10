# BUG-REPORT

- 扫描时间：2026-12-09T13:47:51Z 起
- HEAD：a12a0cfd76ac09c3bf971e91d925793a47c5651a（分支 ui/dense，开始时工作区 clean）
- 环境：Debian 13 x86_64 / root / 4C 11G；node v26.14.0；pnpm 12.23.0；go1.27.3 linux/amd64；docker 29.10；Playwright MCP（headless Chromium）
- 约束：只诊断，不修改业务代码，不提交 commit

## 进度

- [x] 阶段一-1 阅读规范：AGENTS.md、apps/web/SHADCN_RULES.md、apps/web/scripts/check-shadcn.mjs、apps/web/package.json、.github/workflows/ci.yml
- [x] 阶段一-2 前端检查命令
- [x] 阶段一-3 浏览器走查（三种语言）：只走查了 zh-CN。language.tsx:11 把界面语言锁定为 zh-CN，启动时第 16 行会清掉 localStorage 里的语言偏好，setLanguage 也是空操作，所以 zh-TW 和 en 不适用。登录页和注册页在 1440 宽、390 宽下都显示正常（截图 1、2、5、6）
- [ ] 阶段一-4 前端代码层扫描
- [ ] 阶段二 后端

## 执行过的命令

| 命令（目录） | 结果 |
|---|---|
| `git status --short && git rev-parse HEAD`（仓库根） | clean，HEAD 见上 |
| `pnpm run check:shadcn`（apps/web） | 通过，EXIT=0 |
| `pnpm run lint`（apps/web） | 通过，EXIT=0 |
| `pnpm run format:check`（apps/web） | **失败**，EXIT=1，src/pages/admin.tsx |
| `pnpm run build`（apps/web，tsc -b && vite build） | 通过，EXIT=0；有 1 条 Vite 警告（`__dirname`，vite.config.ts:9） |
| `pnpm --dir apps/web run check`（仓库根） | **失败**，停在 format:check，EXIT=1 |
| `npx prettier src/pages/admin.tsx > /tmp/audit/admin.formatted.tsx` + `diff -u` | 只输出到临时文件，没有改动源码 |
| `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/api/favicon.ico`（仓库根） | 404 |
| `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:5173/api/favicon.ico`（仓库根，经 Vite 代理） | 404 |
| `ls -la /tmp/audit/api-data/favicon.ico` | 文件不存在（运行中 API 的 `LANQIN_DATA_DIR=/tmp/audit/api-data`） |

---

## BUG-001 admin.tsx 没按 Prettier 格式化，前端完整检查和 CI 的 Check formatting 步骤都会失败
- 严重级别：P2
- 位置：apps/web/src/pages/admin.tsx:3048
- 状态：已实测复现
- 现象：`pnpm --dir apps/web run check` 在 format:check 阶段退出（exit 1），后面的 build 阶段不会执行。CI 的 `Check formatting` 步骤会因同一个原因失败，ui/dense 的 push 和 PR 门禁都通不过。
- 复现步骤/命令：`cd apps/web && pnpm run format:check`
- 证据：
```
[warn] src/pages/admin.tsx
[warn] Code style issues found in the above file. Run Prettier with --write to fix.
[ELIFECYCLE] Command failed with exit code 1.
```
Prettier diff（输出在临时文件，没有改动源码）：
```
-                      <Download className={cn("h-4 w-4", logoPackUpdate.isPending && "animate-pulse")} />
+                      <Download
+                        className={cn("h-4 w-4", logoPackUpdate.isPending && "animate-pulse")}
+                      />
```
- 根因：最近一次提交（a12a0cf，品牌图标库/logo 包更新相关）改到的 JSX 行超出了行宽，提交前没有跑 format:check。
- 修复建议：只对这个文件执行 `pnpm --dir apps/web exec prettier --write src/pages/admin.tsx`，不要格式化整个仓库。
- 附注（后面单独核实）：同一段代码有硬编码中文文案“正在下载并解压...”“从 GitHub 下载并应用”，没有看到 zh-TW/en 的处理，放到阶段一-4 的 i18n 扫描里确认。

## BUG-002 未上传自定义 favicon 时，每次页面加载 /api/favicon.ico 都返回 404，且没有默认图标兜底
- 严重级别：P3（体验问题，不涉及安全）
- 位置：apps/web/index.html:6；apps/api/internal/app/favicon.go:13-22
- 状态：已实测复现
- 现象：在没有上传过自定义图标的站点上（新部署的默认状态），浏览器每次加载页面都会请求 `/api/favicon.ico` 并得到 404，控制台出现 `Failed to load resource: ... 404 (Not Found) @ /api/favicon.ico`，标签页上也没有图标。桌面宽度和 390 宽的登录页都能复现。
- 复现步骤/命令：确认 `$LANQIN_DATA_DIR/favicon.ico` 不存在 → 打开 `/login` → 查看控制台；或者执行 `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/api/favicon.ico`
- 证据：
```
[ERROR] Failed to load resource: the server responded with a status of 404 (Not Found) @ http://127.0.0.1:5173/api/favicon.ico:1
$ curl ... http://127.0.0.1:8080/api/favicon.ico  -> 404
$ ls /tmp/audit/api-data/favicon.ico -> No such file or directory
```
- 根因：`index.html` 无条件使用 `<link rel="icon" href="/api/favicon.ico">`；`handleGetFavicon` 只读取 `DataDir/favicon.ico`，文件不存在时直接返回 `http.NotFound`；`apps/web/public/` 里只有 `telegram-web-app.js` 和 `theme-boot.js`，没有默认图标。路由注册本身没有问题（router_auth.go:44）。
- 修复建议（二选一）：① 后端在文件不存在时回退到一个内置的默认 ICO（可以用 `embed` 嵌入），保留现有的缓存头；② 在 `apps/web/public/` 里加一个默认 `favicon.ico`，后端在没有自定义文件时 302 跳转到它，或者由前端在请求失败时回退。admin.tsx:2684 上传后刷新 `?v=` 的逻辑不受影响。
- 附注：之前截图 3、4（390 宽）的白屏经过复核不是缺陷，是截图时懒加载分块还没加载完；重新截的截图 5、6 显示正常，注册页的邮箱前缀和域名选择框会换成上下两行，没有溢出。

### 附：代码观察（不算缺陷，P4 / 建议清理）
- apps/web/src/lib/language.tsx:23-24、28-29 的注释说「i18n 单测会切换 activeLanguage 校验三套词条」，实际情况对不上：apps/web 里没有任何 `*.test.*` 文件，package.json 也没有 test 脚本或 vitest/jest；`activeLanguage` 是模块级 const，外部改不了；第 52-55 行说明词条表已经删掉，`translateUiText` 原样返回传入的字符串。
- language.tsx:30-39 `initialActiveLanguage` 读取 localStorage 的分支走不到，因为第 16 行在它之前就把这个键删掉了。
- 下面这些 zh-TW/en 分支只接收界面语言（调用方都来自 `useLanguage()` 或 `getInitialLanguage()`），运行时走不到：mail.tsx:7212-7222（quoteMessage，调用点在 2323/2365/2391）、mail-format.ts:82-91、translation-offer.ts:50-56（调用点在 mail-detail.tsx:573/580/624）。
- 建议：要么删掉这些死分支和过时注释，要么在恢复多语言时补上对应的单测。

### 附：非缺陷警告
- vite.config.ts:9 使用了 `__dirname`。Vite 提示将来默认的 `configLoader: 'native'` 不支持它，现在只是警告，不影响构建。建议以后改成 `import.meta.dirname`。不单独编号。
