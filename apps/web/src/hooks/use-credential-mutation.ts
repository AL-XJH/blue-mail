import { useEffect } from "react"
import { useMutation, type UseMutationOptions } from "@tanstack/react-query"
import { credentialMutationOptions } from "@/lib/auth-session"

// 仅用于通过回调或 mutateAsync 处理结果的表单。gcTime 只在观察者解绑后生效，
// 因此成功或失败后都要释放观察者仍持有的密码、验证码和 FormData。
export function useCredentialMutation<TData, TVariables = void, TContext = unknown>(
  options: UseMutationOptions<TData, Error, TVariables, TContext>
) {
  const { status, reset, isPending, mutate, mutateAsync } = useMutation({
    ...options,
    ...credentialMutationOptions,
  })
  useEffect(() => {
    if (status === "success" || status === "error") reset()
  }, [status, reset])
  return { isPending, mutate, mutateAsync }
}
