import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Upload, X } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { profileActionIconClassName } from "@/components/profile-fields"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { api } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { applyContactChange } from "@/lib/profile-contact"
import { readContactFile } from "@/lib/profile-contact-import"
import { type ContactDraft } from "@/lib/profile-contact-input"
import { refreshAfterWrite } from "@/lib/query-cache"

const perPage = 20
const mutationKey = ["profile-contact"]
type Preview = Awaited<ReturnType<typeof readContactFile>>

export default function ContactImport({
  directory,
  disabled,
  onClose,
}: {
  directory: ReadonlyMap<string, unknown>
  disabled: boolean
  onClose: () => void
}) {
  const client = useQueryClient()
  const fileId = React.useId()
  const notesId = React.useId()
  const allId = React.useId()
  const [reading, setReading] = React.useState(false)
  const [preview, setPreview] = React.useState<Preview>()
  const [selection, setSelection] = React.useState(new Set<string>())
  const [includeNotes, setIncludeNotes] = React.useState(false)
  const [page, setPage] = React.useState(1)
  const [error, setError] = React.useState("")
  const [status, setStatus] = React.useState("")
  const [stopping, setStopping] = React.useState(false)
  const stop = React.useRef(false)
  const generation = authSessionGeneration()
  React.useLayoutEffect(() => {
    stop.current = false
    return () => {
      stop.current = true
    }
  }, [])

  async function read(file: File) {
    setReading(true)
    setPreview(undefined)
    setError("")
    setStatus("")
    setPage(1)
    setIncludeNotes(false)
    try {
      const result = await readContactFile(file)
      setPreview(result)
      setSelection(
        new Set(result.items.filter((item) => !directory.has(item.email)).map((item) => item.email))
      )
    } catch (err) {
      setError(err instanceof Error ? err.message : uiText("文件读取失败"))
    } finally {
      setReading(false)
    }
  }

  const available = React.useMemo(
    () => preview?.items.filter((item) => !directory.has(item.email)) ?? [],
    [directory, preview]
  )
  const chosen = available.filter((item) => selection.has(item.email))
  const pages = Math.ceil(available.length / perPage)
  const current = Math.max(1, Math.min(page, pages))
  const visible = available.slice((current - 1) * perPage, current * perPage)
  // 与手动新增、编辑和删除共用写入锁。关闭窗口或切换账号后，只等待当前一笔，不再发送下一笔。
  const batch = useMutation({
    mutationKey,
    networkMode: "always",
    retry: false,
    gcTime: 0,
    mutationFn: async (drafts: ContactDraft[]) => {
      const active = () => !stop.current && generation === authSessionGeneration()
      if (!active()) return
      setError("")
      setStatus(uiText("正在核对最新通讯录…"))
      const latest = await client.fetchQuery({
        queryKey: ["contacts"],
        queryFn: api.contacts,
        staleTime: 0,
        retry: false,
        networkMode: "always",
      })
      const existing = new Set(latest.items.map((item) => item.email.toLowerCase()))
      let saved = 0
      let skipped = 0
      for (const draft of drafts) {
        if (!active()) break
        if (existing.has(draft.email)) {
          skipped++
          continue
        }
        setStatus(uiText("已导入 {0} 人，正在处理 {1}", [saved, draft.email]))
        try {
          await applyContactChange(client, { action: "save", previous: null, draft }, generation)
          saved++
        } catch {
          // 回执不确定时停止，重新读取成功项，绝不自动重放其余写入。
          if (generation !== authSessionGeneration()) return
          setStatus(uiText("已确认导入 {0} 人。", [saved]))
          setError(
            uiText("未能确认 {0} 的保存结果，导入已暂停。请核对通讯录后再试。", [draft.email])
          )
          await refreshAfterWrite(client, ["contacts"])
          return
        }
      }
      if (generation === authSessionGeneration()) {
        setStatus(
          uiText(
            stop.current
              ? "已停止，导入 {0} 人，跳过已有邮箱 {1} 个。"
              : "导入完成，新增 {0} 人，跳过已有邮箱 {1} 个。",
            [saved, skipped]
          )
        )
      }
    },
    onError: () => {
      if (generation !== authSessionGeneration()) return
      setStatus("")
      setError(uiText("无法核对最新通讯录，本次未导入。请关闭并重试。"))
    },
  })
  function start() {
    if (disabled || reading || !chosen.length || client.isMutating({ mutationKey })) return
    stop.current = false
    setStopping(false)
    batch.mutate(chosen.map((item) => (includeNotes ? item : { ...item, note: "" })))
  }
  const busy = batch.isPending
  return (
    <DialogContent
      aria-describedby={undefined}
      className="min-w-0"
      onEscapeKeyDown={(event) => {
        if (
          event.target instanceof HTMLInputElement &&
          event.target.hasAttribute("data-pagination-jump")
        )
          event.preventDefault()
      }}
    >
      <DialogHeader>
        <DialogTitle>{uiText("导入联系人")}</DialogTitle>
      </DialogHeader>
      <div className="min-w-0 space-y-2">
        <Label htmlFor={fileId}>{uiText("选择 vCard 文件 (.vcf)")}</Label>
        <Input
          id={fileId}
          type="file"
          accept=".vcf,text/vcard"
          disabled={reading || busy}
          onChange={(event) => {
            const file = event.currentTarget.files?.[0]
            event.currentTarget.value = ""
            if (file) void read(file)
          }}
        />
        <p className="text-xs text-muted-foreground">
          {uiText(
            "支持 LapisMail 导出的 UTF-8 名片，每张一个邮箱。文件最多 2 MB、500 张名片。已有邮箱将跳过。"
          )}
        </p>
      </div>
      {reading && <p role="status">{uiText("正在读取文件…")}</p>}
      {preview && !busy && (
        <div className="min-w-0 space-y-2 text-sm">
          <p role="status">
            {uiText("可新增 {0} 人，已有 {1} 人，重复或格式不支持 {2} 张。", [
              available.length,
              preview.items.length - available.length,
              preview.skipped,
            ])}
          </p>
          {available.length > 0 && (
            <>
              <div className="flex flex-wrap items-center gap-2">
                <Checkbox
                  id={allId}
                  checked={
                    !chosen.length
                      ? false
                      : chosen.length === available.length
                        ? true
                        : "indeterminate"
                  }
                  onCheckedChange={(value) =>
                    setSelection(
                      value === true ? new Set(available.map((item) => item.email)) : new Set()
                    )
                  }
                />
                <Label htmlFor={allId}>{uiText("全选可新增联系人")}</Label>
                <Checkbox
                  id={notesId}
                  className="ml-auto"
                  checked={includeNotes}
                  onCheckedChange={(value) => setIncludeNotes(value === true)}
                />
                <Label htmlFor={notesId}>{uiText("同时导入备注")}</Label>
              </div>
              <div className="max-h-[32svh] overflow-auto divide-y" key={current}>
                {visible.map((item) => (
                  <div key={item.email} className="flex items-start gap-2 py-2 px-1">
                    <Checkbox
                      aria-label={uiText("导入 {0}", [item.email])}
                      checked={selection.has(item.email)}
                      onCheckedChange={(value) => {
                        const next = new Set(selection)
                        if (value === true) next.add(item.email)
                        else next.delete(item.email)
                        setSelection(next)
                      }}
                    />
                    <div className="min-w-0 wrap-anywhere">
                      <p>{item.name}</p>
                      <p className="text-xs text-muted-foreground">{item.email}</p>
                      {includeNotes && item.note && (
                        <p className="whitespace-pre-wrap text-xs">{item.note}</p>
                      )}
                    </div>
                  </div>
                ))}
              </div>
              <PaginationBar
                page={current}
                totalPages={pages}
                totalItems={available.length}
                onPageChange={setPage}
              />
            </>
          )}
        </div>
      )}
      {status && (
        <p role="status" className="wrap-anywhere text-sm">
          {status}
        </p>
      )}
      {error && (
        <p role="alert" className="wrap-anywhere text-sm text-destructive">
          {error}
        </p>
      )}
      <DialogFooter className="[&>button]:min-w-0">
        {busy ? (
          <Button
            type="button"
            variant="outline"
            className={profileActionIconClassName}
            disabled={stopping}
            onClick={() => {
              stop.current = true
              setStopping(true)
            }}
          >
            <ActionLabel icon={X} pendingText={stopping ? uiText("正在停止…") : undefined}>
              {uiText("停止后续导入")}
            </ActionLabel>
          </Button>
        ) : (
          <>
            <Button
              type="button"
              variant="outline"
              className={profileActionIconClassName}
              onClick={onClose}
            >
              <ActionLabel icon={X}>{uiText("关闭")}</ActionLabel>
            </Button>
            <Button type="button" disabled={disabled || reading || !chosen.length} onClick={start}>
              <ActionLabel
                icon={Upload}
                pendingText={reading ? uiText("正在读取文件…") : undefined}
              >
                {uiText("导入已选（{0}）", [chosen.length])}
              </ActionLabel>
            </Button>
          </>
        )}
      </DialogFooter>
    </DialogContent>
  )
}
