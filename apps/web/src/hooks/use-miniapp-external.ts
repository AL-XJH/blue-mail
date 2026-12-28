import { useQuery } from "@tanstack/react-query"
import { useMe } from "@/hooks/use-me"
import { api, type Mailbox, type ExternalImapFolder, type ListResponse } from "@/lib/api"
import { checkedExternalAccounts, externalMailScope } from "@/lib/mail-validation"
import { hasPermission } from "@/lib/permissions"

function visibleFolders(page: ListResponse<ExternalImapFolder>) {
  const seen = new Set<string>()
  return page.items.filter((item) => {
    if (item?.hidden || typeof item?.name !== "string" || !item.name.trim() || seen.has(item.name))
      return false
    if (item.displayName != null && typeof item.displayName !== "string") return false
    seen.add(item.name)
    return true
  })
}

// Telegram 兑换会话后才确认权限。目录请求按账号隔离，不阻塞本地收件箱首屏。
export function useMiniAppExternal(
  enabled: boolean,
  mailboxes: Mailbox[],
  selection: { id: string; scope: string } | undefined,
  folderName: string
) {
  const me = useMe({ enabled, retry: false })
  const user = enabled ? me.data?.user : undefined
  const allowed = hasPermission(user, "mail.access") && hasPermission(user, "mail.messages.read")
  const list = useQuery({
    queryKey: ["miniapp-external", user?.id],
    queryFn: api.externalMailAccounts,
    select: checkedExternalAccounts,
    enabled: allowed,
    retry: false,
    staleTime: 60_000,
    gcTime: 0,
  })
  const accounts =
    allowed && list.isSuccess
      ? list.data.items.filter((account) =>
          mailboxes.some((box) => box.id === account.mailboxId && box.access !== "read")
        )
      : []
  const accountId = selection?.id
  const account = accounts.find(
    (item) => item.id === accountId && externalMailScope(item) === selection?.scope
  )
  const directory = useQuery({
    queryKey: ["miniapp-folders", user?.id, externalMailScope(account)],
    queryFn: () => api.externalFolders(account!.id),
    select: visibleFolders,
    enabled: !!account,
    retry: false,
    staleTime: 60_000,
    gcTime: 0,
  })
  const folders = account && directory.isSuccess ? directory.data : []
  const folder =
    folders.find((item) => item.name === folderName) ??
    folders.find((item) => item.role === "Inbox") ??
    folders[0]
  return {
    account,
    accounts,
    folders,
    folder,
    refreshFolders: directory.refetch,
    canSend: hasPermission(user, "mail.messages.send"),
    canOrganize: hasPermission(user, "mail.messages.organize"),
    canDownload: hasPermission(user, "mail.attachments.download"),
    error:
      enabled && me.isError
        ? "无法确认外部邮箱权限"
        : allowed && list.isError
          ? "无法加载外部邮箱"
          : accountId && !account && (list.isSuccess || (!!user && !allowed))
            ? "外部邮箱不可用，请切换邮箱"
            : account && directory.isError
              ? "无法加载外部文件夹"
              : account && directory.isSuccess && !folder
                ? "没有可用的外部文件夹"
                : "",
    retry: () => {
      if (me.isError) void me.refetch()
      else if (account) void directory.refetch()
      else if (allowed) void list.refetch()
    },
  }
}
