# 决策记录

本文件记录本项目做过的、会影响后续判断的产品与技术决策。与这些决策冲突的"缺陷"报告按决策处理，不改代码。

## D1 界面单语（2026-12-10）

界面语言固定 `zh-CN`，不保留多语言词条表与语言切换控件。`apps/web/src/lib/language.tsx` 锁定 zh-CN，`translateUiText` 原样返回，启动时清掉 `localStorage["lanqin:language"]`。

后果：所有"缺 en / zh-TW 支持""没有语言切换器""文案未走 uiText"的报告一律 wontfix。

## D2 密码规则以后端为准（2026-12-10）

`validatePasswordStrength`：10–128 字节、同时含字母与数字、拒绝弱口令（库 ≥200 条）与"与邮箱 localpart 过于相似"。前端只做提示，不重复实现规则。

## D3 敏感密钥 fail-closed（2026-12-10）

未配置加密键时，敏感设置（通知、webhook 等）写入一律 400，不落明文；已存在明文可读，新写入带 `enc:v1:`。

## D4 API token scope（2026-12-10）

普通用户不得签发 `*` scope，只有 `userHasAdminAccess` 可以；依赖旧行为的测试已改写并补 403 用例。

## D5 混合收件人拆分投递（2026-12-10）

按域拆分：本域直投 + 其他域整封入 `send_queue`；两部分都成功才算成功，任一部分终态失败则整封 failed。

## D6 测试环境可移植（2026-12-10）

备份/维护/保留相关测试使用私有属主 0700 的 `t.TempDir()`（各包 `TestMain` 统一设置 `TMPDIR`），CI 与本地统一 `TZ=UTC`。生产侧 `trustedMaintenanceParent` 不放宽。

## D7 后端校验补齐（2026-12-10）

`normalizeEmail` 不再静默改写非法邮箱，改为 400；域名长度 ≤253、每段 1–63；显示名拒绝 C0/C1 与 U+200B-200F、U+202A-202E、U+2066-2069、U+FEFF。

## D8 Telegram webhook secret 哈希化（2026-12-10）

`telegram_webhook_secret` 存 `sha256:<hex>`（沿用原字段，靠前缀区分），启动时幂等迁移；读路径对明文做 sha256 后常量时间比较兼容旧值，管理界面只显示末 4 位。

## D9 DKIM 私钥不加密（decided-not-do）

私钥加密会与"匹配 DKIM 键"逻辑和备份导出/恢复强耦合，收益不抵改造成本。接受私钥以文件权限保护。

## D10 TOTP secret 明文存库（decided-not-do）

现有设计如此，加密需要独立的密钥生命周期管理，暂不引入。生产环境依赖数据库文件权限。

## D11 不做（暂不规划）

- 忘记密码 / 自助重置：仓库没有 reset 接口与邮件模板，需单独设计。
- 共享邮件搜索、消息服务端分页：属功能改造，需同时改 API 契约与前端选择器。
- 部署层权衡项（access_log 关闭、rspamd worker-proxy 绑地址等）：按现部署拓扑接受。

## D12 与上游脱钩（2026-12-10）

本仓库独立演进，不再 `rebase` / 合并上游 LanQin996。上游的 AGENTS.md、CI 与代码规范不再适用；规范以本仓库 `AGENTS.md` 为准。
