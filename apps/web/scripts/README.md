# apps/web/scripts

只保留 `check-shadcn.mjs`（`pnpm check:shadcn` 使用）。

其余 83 个历史回归脚本（`.cjs` / `.test.mjs` / `.test.html` / `README-regression-117.md`）
已在 2026-12-08 归档，不在仓库内，避免继续维护无自动消费者的 1.5 万行脚本。
归档包：DE-Bero `/root/archive/blue-mail-web-scripts-archive-20261208.tar.gz`。
需要复跑某个旧回归时从归档解出，不要直接加回 `package.json`。
