import { useQuery, type QueryKey, type UseQueryOptions } from "@tanstack/react-query"

// 路由层仍与懒加载分块并行请求数据。enabled 只阻止自动请求，离开分区后还要
// 解除订阅，避免旧缓存更新重绘当前页。返回分区时由同一个查询键恢复并核对缓存。
export function useSectionQuery<T, K extends QueryKey>(
  options: UseQueryOptions<T, Error, T, K> & { enabled: boolean }
) {
  return useQuery({ ...options, subscribed: options.enabled })
}
