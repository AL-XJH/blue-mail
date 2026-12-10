// 分页索引必须跟着实际页数收缩。末页批量删除/归档后（或另一端删信后自动刷新），
// infinite query 的 pages 变短，而索引还留在旧值：列表会回退去渲染 pages[0]，
// 页脚却按旧索引算，出现「31–30 / 30」「2 / 1」，第 2 页起重复第 1 页内容，
// 「下一页」永远可点但没有新内容。
//
// pageCount <= 0 表示数据还没到（key 刚切换/首屏加载），此时不能把索引归零，
// 否则切筛选或刷新会把用户所在的页码重置掉。
export function clampPageIndex(pageIndex: number, pageCount: number): number {
  if (!Number.isFinite(pageIndex) || pageIndex <= 0) return 0
  if (!Number.isFinite(pageCount) || pageCount <= 0) return pageIndex
  return Math.min(Math.trunc(pageIndex), Math.trunc(pageCount) - 1)
}
