import { useEffect } from "react"
import { useMutation, type UseMutationOptions } from "@tanstack/react-query"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { ApiError } from "@/lib/ui-errors"

type WriteOptions<TData, TVariables, TContext> = UseMutationOptions<
  TData,
  Error,
  TVariables,
  TContext
> & {
  mutationFn: NonNullable<UseMutationOptions<TData, Error, TVariables, TContext>["mutationFn"]>
}

// TanStack Query 在 onMutate 后异步派发，期间可能换号或降权。每次 execute 在首个
// await 之前固定 meta，即使观察者重渲染替换了 options，也能核对提交时的会话。
export function useSessionMutation<TData, TVariables = void, TContext = unknown>(
  options: WriteOptions<TData, TVariables, TContext>
) {
  return useMutation<TData, Error, TVariables, TContext>({
    ...options,
    ...credentialMutationOptions,
    meta: { ...options.meta, sessionGeneration: authSessionGeneration() },
    mutationFn: (input, context) => {
      if (context.meta?.sessionGeneration !== authSessionGeneration())
        throw new ApiError(401, "unauthorized")
      return options.mutationFn(input, context)
    },
    onSuccess: (data, input, result, context) => {
      if (context.meta?.sessionGeneration === authSessionGeneration())
        return options.onSuccess?.(data, input, result, context)
    },
    onError: (error, input, result, context) => {
      if (context.meta?.sessionGeneration === authSessionGeneration())
        return options.onError?.(error, input, result, context)
    },
    onSettled: (data, error, input, result, context) => {
      if (context.meta?.sessionGeneration === authSessionGeneration())
        return options.onSettled?.(data, error, input, result, context)
    },
  })
}

// 仅用于通过回调或 mutateAsync 处理结果的表单。gcTime 只在观察者解绑后生效，
// 因此成功或失败后都要释放观察者仍持有的密码、验证码和 FormData。
export function useCredentialMutation<TData, TVariables = void, TContext = unknown>(
  options: WriteOptions<TData, TVariables, TContext>
) {
  const { status, reset, isPending, mutate, mutateAsync } = useSessionMutation(options)
  useEffect(() => {
    if (status === "success" || status === "error") reset()
  }, [status, reset])
  return { isPending, mutate, mutateAsync }
}
