# Web shadcn/ui 规则

`apps/web` 的业务页面和组件复用 `@/components/ui/*` 中的 shadcn/ui 组件和项目封装。新增组件前先查[现有实现](./src/components/ui)。需要引入官方组件时，在 `apps/web` 下运行 `pnpm dlx shadcn@latest add <component>`，将 `<component>` 换成组件名，检查生成的改动是否保留本地定制。

## 规则

- 遵循 [components.json](./components.json) 的 `new-york` 风格、`neutral` 基色和 Lucide 图标，使用 [src/index.css](./src/index.css) 的主题变量。
- 业务 TSX/JSX 禁止直接写原生 `button`、`input`、`textarea`、`select`、`table`、`thead`、`tbody`、`tr`、`th`、`td`、`dialog`、`aside`。表格各层用 `Table` 系列组件，侧栏用 `Sidebar`。UI 基础组件内部允许使用原生标签。
- 允许 `div`、`span`、`form`、`header`、`main`、`section`、`p`、标题、`a` 等语义或布局标签。
- 业务页面不要在标题下添加说明性小字或副标题。禁止使用 `CardDescription`、`DialogDescription`、`SheetDescription`，需要说明时用清晰的标题、表单 Label、按钮或 Badge。
- 保持细边框和克制留白。检查脚本拦截 `bg-gradient-*`、`{from,via,to,bg,text,border,ring}-blue-*`、`shadow-lg`、`shadow-xl`、`shadow-2xl`、`shadow-primary*`。

## 检查

从仓库根目录执行单项检查或完整 Web 检查。

```bash
pnpm --dir apps/web run check:shadcn
pnpm --dir apps/web run check
```

[检查脚本](./scripts/check-shadcn.mjs) 逐行匹配 `src` 下的 `.tsx` 和 `.jsx`，跳过 `components/ui/` 和 `dist/`。导入、注释也可能命中，标题下的普通文案仍需人工审查。`check` 还运行 ESLint、Prettier 检查、TypeScript 和 Vite 构建。[脚本回归测试](./scripts/README.md) 需另行运行。
