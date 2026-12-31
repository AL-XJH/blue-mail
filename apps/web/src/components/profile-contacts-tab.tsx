import type { ComponentProps } from "react"
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { uiText } from "@/lib/language"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { authSessionGeneration } from "@/lib/auth-session"
import { applyContactChange, type ContactChange } from "@/lib/profile-contact"
import ContactsSection from "@/components/profile-contacts"

type Props = Omit<
  ComponentProps<typeof ContactsSection>,
  "pending" | "savingForm" | "onSave" | "onDelete"
>

export default function ContactsTab(props: Props) {
  const qc = useQueryClient()
  const contactWrites = { mutationKey: ["profile-contact"] }
  const contactPending = useIsMutating(contactWrites) > 0
  const contactGeneration = authSessionGeneration()
  const contactWrite = useMutation({
    ...contactWrites,
    networkMode: "always",
    retry: false,
    gcTime: 0,
    mutationFn: ({ change, generation }: { change: ContactChange; generation: number }) =>
      applyContactChange(qc, change, generation),
    onSettled: (_, error, { change, generation }) => {
      if (generation !== authSessionGeneration()) return
      const deleting = change.action === "delete"
      if (!error) {
        toast({ title: uiText(deleting ? "联系人已删除" : "联系人已保存") })
        return
      }
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = status === 0 || status === 408 || status >= 500
      toast({
        title: uiText(
          uncertain ? "无法确认操作结果，请核对最新联系人" : deleting ? "删除失败" : "保存失败"
        ),
        description: errorMessage(error),
        variant: "destructive",
      })
      if (uncertain || status === 404 || status === 409) {
        return refreshAfterWrite(qc, ["contacts"])
      }
    },
  })
  async function submitContactChange(change: ContactChange) {
    if (contactGeneration !== authSessionGeneration() || qc.isMutating(contactWrites)) return false
    try {
      await contactWrite.mutateAsync({ change, generation: contactGeneration })
      return contactGeneration === authSessionGeneration()
    } catch {
      return false
    }
  }
  // 导入和删除也会占用写入锁，只有本页发起的保存才显示表单进度。
  const change = contactWrite.isPending ? contactWrite.variables.change : undefined
  return (
    <ContactsSection
      {...props}
      pending={contactPending}
      savingForm={change?.action === "save" ? (change.previous ? "edit" : "create") : undefined}
      onSave={(form, previous) =>
        submitContactChange({
          action: "save",
          previous,
          draft: {
            name: String(form.get("name") || ""),
            email: String(form.get("email") || ""),
            note: String(form.get("note") || ""),
          },
        })
      }
      onDelete={(previous) => submitContactChange({ action: "delete", previous })}
    />
  )
}
