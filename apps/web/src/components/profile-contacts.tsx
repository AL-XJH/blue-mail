import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Copy, Download, PencilLine, Search, Trash2, X } from "lucide-react"
import { type Contact as AddressBookContact } from "@/lib/api"
import { Button } from "@/components/ui/button"
import { contactsToVCard } from "@/lib/contact-vcard"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/ui/label"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
  DialogTrigger,
} from "@/components/ui/dialog"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Field, EmptyState } from "@/components/profile-fields"

const contactsPerPage = 50

export default function ContactsSection({
  items,
  loading,
  failed,
  onRetry,
  onSave,
  onDelete,
  onCopy,
  pending,
}: {
  items: AddressBookContact[]
  loading: boolean
  failed: boolean
  onRetry: () => void
  onSave: (form: FormData) => Promise<boolean>
  onDelete: (id: string) => Promise<unknown>
  onCopy: (text: string) => void
  pending: boolean
}) {
  useUiLanguage()

  const [search, setSearch] = React.useState("")
  const [page, setPage] = React.useState(1)
  const searchInput = React.useRef<HTMLInputElement>(null)
  function changeSearch(value: string) {
    setSearch(value)
    setPage(1)
  }
  // 整份通讯录只建立一次搜索文本，先匹配再分页，避免每次输入都挂载所有操作按钮。
  const searchText = React.useMemo(
    () => items.map((item) => [item.name, item.email, item.note].join(" ").toLowerCase()),
    [items]
  )
  const matches = React.useMemo(() => {
    const query = search.trim().toLowerCase()
    if (!query) return items
    const terms = query.split(/\s+/)
    return items.filter((_, index) => terms.every((term) => searchText[index].includes(term)))
  }, [items, search, searchText])
  const pages = Math.max(1, Math.ceil(matches.length / contactsPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * contactsPerPage
  const pageItems = matches.slice(start, start + contactsPerPage)
  const [selectedIds, setSelectedIds] = React.useState<ReadonlySet<string>>(() => new Set())
  // 跨页、跨搜索保留选择。始终从当前通讯录取值，不导出已删除或编辑前的记录。
  const selected = React.useMemo(
    () => (selectedIds.size ? items.filter((item) => selectedIds.has(item.id)) : []),
    [items, selectedIds]
  )
  const selectedEmails = React.useMemo(
    () => selected.map((item) => item.email).join(", "),
    [selected]
  )
  const pageSelected = pageItems.filter((item) => selectedIds.has(item.id)).length
  const selectContacts = React.useCallback((contacts: AddressBookContact[], checked: boolean) => {
    setSelectedIds((current) => {
      const next = new Set(current)
      for (const item of contacts) {
        if (checked) next.add(item.id)
        else next.delete(item.id)
      }
      return next
    })
  }, [])
  const selectPageId = React.useId()
  const actionsDisabled = loading || failed || pending
  // 删除末页最后一项时回到上一页，后续新增联系人也保留当前页。
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])
  const [editing, setEditing] = React.useState<AddressBookContact | null>(null)
  const contactsByEmail = React.useMemo(
    () => new Map(items.map((item) => [item.email.toLowerCase(), item])),
    [items]
  )
  const saving = React.useRef(false)
  async function submitContact(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (saving.current || pending) return
    const form = event.currentTarget
    const data = new FormData(form)
    // 服务端按邮箱地址更新联系人。修改地址会创建另一条记录。
    if (editing) {
      data.set("email", editing.email)
    } else {
      // 新增与更新共用同一个接口。即使浏览器自动填充未触发 change，也不能静默覆盖已有备注。
      if (loading || failed) return
      const existing = contactsByEmail.get(
        String(data.get("email") || "")
          .trim()
          .toLowerCase()
      )
      if (existing) {
        setEditing(existing)
        return
      }
    }
    saving.current = true
    try {
      if (await onSave(data)) {
        if (editing) setEditing(null)
        else form.reset()
      }
    } finally {
      saving.current = false
    }
  }
  const [deleteTargetId, setDeleteTargetId] = React.useState("")
  const [removing, setRemoving] = React.useState<AddressBookContact | null>(null)
  async function removeContact(id: string) {
    if (deleteTargetId) return
    setDeleteTargetId(id)
    try {
      await onDelete(id)
      setRemoving(null)
    } catch {
      // 错误 toast 由 mutation 层处理，保留弹窗方便重试。
    } finally {
      setDeleteTargetId("")
    }
  }
  return (
    <div className="grid gap-6 lg:grid-cols-[380px_minmax(0,1fr)]">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("新增联系人")}</CardTitle>
        </CardHeader>
        <CardContent>
          <ContactForm
            pending={pending && !editing && !deleteTargetId}
            onSubmit={submitContact}
            contactsByEmail={contactsByEmail}
            checking={loading}
            checkFailed={failed}
            onRetry={onRetry}
          />
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CardTitle>{uiText("联系人列表")}</CardTitle>
            <span role="status" className="ml-auto text-xs tabular-nums text-muted-foreground">
              {loading
                ? uiText("加载中...")
                : !failed && uiText("{0} / {1} 人", [matches.length, items.length])}
            </span>
            <ExportContacts
              key={selected.length ? "selected" : "all"}
              items={selected.length ? selected : matches}
              selected={!!selected.length}
              filtered={!!search.trim()}
              disabled={actionsDisabled || (!selected.length && !matches.length)}
            />
          </div>
          <div className="relative">
            <Search
              aria-hidden
              className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              ref={searchInput}
              type="search"
              className="px-9 [&::-webkit-search-cancel-button]:hidden"
              aria-label={uiText("搜索联系人")}
              placeholder={uiText("搜索姓名、邮箱或备注")}
              value={search}
              onChange={(event) => changeSearch(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Escape" && !event.nativeEvent.isComposing) changeSearch("")
              }}
            />
            {search && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="absolute right-0 top-0 size-9"
                aria-label={uiText("清空搜索")}
                onClick={() => {
                  changeSearch("")
                  searchInput.current?.focus()
                }}
              >
                <X />
              </Button>
            )}
          </div>
        </CardHeader>
        <CardContent className="space-y-2">
          {failed && (
            <div role="alert" className="flex items-center justify-between gap-2 text-sm">
              {uiText("联系人加载失败")}
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={loading}
                onClick={onRetry}
              >
                {uiText("重试")}
              </Button>
            </div>
          )}
          {(pageItems.length > 0 || selected.length > 0) && (
            <div className="flex flex-wrap items-center gap-2 px-3">
              {pageItems.length > 0 && (
                <>
                  <Checkbox
                    id={selectPageId}
                    checked={
                      pageSelected === 0
                        ? false
                        : pageSelected === pageItems.length
                          ? true
                          : "indeterminate"
                    }
                    onCheckedChange={(value) => selectContacts(pageItems, value === true)}
                  />
                  <Label htmlFor={selectPageId} className="text-xs">
                    {uiText("全选本页")}
                  </Label>
                </>
              )}
              {selected.length > 0 && (
                <>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="ml-auto"
                    disabled={actionsDisabled}
                    onClick={() => onCopy(selectedEmails)}
                  >
                    <Copy />
                    {uiText("复制已选邮箱（{0}）", [selected.length])}
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={() => setSelectedIds(new Set())}
                  >
                    {uiText("清空选择")}
                  </Button>
                  <details className="w-full min-w-0 text-xs text-muted-foreground">
                    <summary className="cursor-pointer">
                      {uiText("查看已选（共 {0} 人，本页 {1} 人）", [
                        selected.length,
                        pageSelected,
                      ])}
                    </summary>
                    <p className="mt-2 max-h-32 overflow-auto wrap-anywhere select-text">
                      {selectedEmails}
                    </p>
                  </details>
                </>
              )}
            </div>
          )}
          {pages > 1 && (
            <nav aria-label={uiText("联系人分页")} className="pb-2">
              <PaginationBar
                page={currentPage}
                totalPages={pages}
                totalItems={matches.length}
                onPageChange={setPage}
              />
            </nav>
          )}
          {pageItems.map((item) => (
            <ContactRow
              key={item.id}
              item={item}
              selected={selectedIds.has(item.id)}
              onSelect={selectContacts}
              pending={pending}
              onCopy={onCopy}
              onEdit={setEditing}
              onRemove={setRemoving}
            />
          ))}
          {!loading && !failed && matches.length === 0 && (
            <EmptyState text={uiText(items.length ? "没有匹配的联系人" : "暂无联系人")} />
          )}
        </CardContent>
      </Card>
      <Dialog
        open={!!editing}
        onOpenChange={(open) => {
          if (!open && !saving.current) setEditing(null)
        }}
      >
        <DialogContent closeDisabled={pending} aria-busy={pending} aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle>{uiText("编辑联系人")}</DialogTitle>
          </DialogHeader>
          {editing && (
            <ContactForm
              key={editing.id}
              item={editing}
              pending={pending}
              onSubmit={submitContact}
              onCancel={() => setEditing(null)}
            />
          )}
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!removing}
        title="删除联系人？"
        description={
          removing ? uiMessage("{0} 将从联系人列表中移除。", [removing.email]) : undefined
        }
        confirmText="删除联系人"
        destructive
        pending={!!deleteTargetId}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        onConfirm={() => {
          if (removing) void removeContact(removing.id)
        }}
      />
    </div>
  )
}

// 搜索和弹窗只改变可见集合或选中项，保留仍在当前页的联系人行。
const ContactRow = React.memo(function ContactRow({
  item,
  selected,
  onSelect,
  pending,
  onCopy,
  onEdit,
  onRemove,
}: {
  item: AddressBookContact
  selected: boolean
  onSelect: (items: AddressBookContact[], checked: boolean) => void
  pending: boolean
  onCopy: (text: string) => void
  onEdit: (item: AddressBookContact) => void
  onRemove: (item: AddressBookContact) => void
}) {
  return (
    <div className="flex items-center gap-2 rounded-lg bg-muted/40 p-3 has-[[aria-checked=true]]:bg-accent">
      <Checkbox
        checked={selected}
        aria-label={uiText("选择联系人 {0}", [item.email])}
        onCheckedChange={(value) => onSelect([item], value === true)}
      />
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-medium">{item.name}</div>
        <div className="truncate text-xs text-muted-foreground">
          {item.email}
          {item.note ? ` · ${item.note}` : ""}
        </div>
      </div>
      <div className="flex shrink-0 gap-1">
        <Button
          variant="ghost"
          size="icon"
          className="size-8"
          aria-label={uiText("复制邮箱 {0}", [item.email])}
          onClick={() => onCopy(item.email)}
        >
          <Copy className="h-4 w-4" />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8"
          aria-label={uiText("编辑联系人 {0}", [item.email])}
          disabled={pending}
          onClick={() => onEdit(item)}
        >
          <PencilLine />
        </Button>
        <Button
          variant="ghost"
          size="icon"
          className="size-8 text-destructive"
          aria-label={uiText("删除联系人 {0}", [item.email])}
          disabled={pending}
          onClick={() => onRemove(item)}
        >
          <Trash2 className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
})

function ContactForm({
  item,
  pending,
  onSubmit,
  onCancel,
  contactsByEmail,
  checking,
  checkFailed,
  onRetry,
}: {
  item?: AddressBookContact
  pending: boolean
  onSubmit: (event: React.FormEvent<HTMLFormElement>) => void
  onCancel?: () => void
  contactsByEmail?: Map<string, AddressBookContact>
  checking?: boolean
  checkFailed?: boolean
  onRetry?: () => void
}) {
  const [address, setAddress] = React.useState("")
  const existing = contactsByEmail?.get(address)
  const hintId = React.useId()
  return (
    <form onSubmit={onSubmit} onReset={() => setAddress("")}>
      <fieldset className="min-w-0 space-y-4" disabled={pending}>
        <Field label={uiText("姓名")}>
          <Input
            name="name"
            defaultValue={item?.name}
            placeholder={uiText("张三")}
            maxLength={80}
          />
        </Field>
        <Field label={uiText(item ? "邮箱（不可更改）" : "邮箱")}>
          <Input
            name="email"
            type="email"
            defaultValue={item?.email}
            readOnly={!!item}
            onChange={(event) => setAddress(event.currentTarget.value.trim().toLowerCase())}
            aria-describedby={existing ? hintId : undefined}
            maxLength={254}
            required
          />
        </Field>
        {existing && (
          <p id={hintId} role="status" className="wrap-anywhere text-sm text-muted-foreground">
            {uiText("该邮箱已属于联系人「{0}」。请打开原记录编辑，当前填写的内容将保留。", [
              existing.name,
            ])}
          </p>
        )}
        <Field label={uiText("备注")}>
          <Textarea name="note" defaultValue={item?.note} rows={2} />
        </Field>
        <div className="flex justify-end gap-2">
          {onCancel && (
            <Button type="button" variant="outline" onClick={onCancel}>
              {uiText("取消")}
            </Button>
          )}
          {checkFailed && !checking ? (
            <Button type="button" variant="outline" className="w-full" onClick={onRetry}>
              {uiText("无法核对邮箱，重新加载联系人")}
            </Button>
          ) : (
            <Button type="submit" disabled={checking} className={item ? undefined : "w-full"}>
              {pending
                ? uiText("保存中...")
                : checking
                  ? uiText("正在核对邮箱…")
                  : existing
                    ? uiText("编辑已有联系人")
                    : uiText(item ? "保存修改" : "保存联系人")}
            </Button>
          )}
        </div>
      </fieldset>
    </form>
  )
}

function ExportContacts({
  items,
  selected,
  filtered,
  disabled,
}: {
  items: AddressBookContact[]
  selected: boolean
  filtered: boolean
  disabled: boolean
}) {
  const [open, setOpen] = React.useState(false)
  const [includeNotes, setIncludeNotes] = React.useState(false)
  const [failed, setFailed] = React.useState(false)
  const notesId = React.useId()
  function download() {
    if (disabled) return
    try {
      const file = new Blob([contactsToVCard(items, includeNotes)], {
        type: "text/vcard;charset=utf-8",
      })
      const link = document.createElement("a")
      const url = URL.createObjectURL(file)
      window.setTimeout(() => URL.revokeObjectURL(url), 30_000)
      link.href = url
      link.download = "blue-mail-contacts.vcf"
      link.click()
      setOpen(false)
    } catch {
      setFailed(true)
    }
  }
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setIncludeNotes(false)
        setFailed(false)
        setOpen(next)
      }}
    >
      <DialogTrigger asChild>
        <Button type="button" variant="outline" size="sm" disabled={disabled}>
          <Download />
          {uiText(selected ? "导出已选" : "导出")}
        </Button>
      </DialogTrigger>
      <DialogContent aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>
            {uiText(
              selected
                ? "导出已选联系人（{0} 人）"
                : filtered
                  ? "导出全部匹配联系人（{0} 人）"
                  : "导出全部联系人（{0} 人）",
              [items.length]
            )}
          </DialogTitle>
        </DialogHeader>
        <div className="flex items-center gap-2">
          <Checkbox
            id={notesId}
            checked={includeNotes}
            onCheckedChange={(value) => setIncludeNotes(value === true)}
          />
          <Label htmlFor={notesId}>{uiText("同时导出备注")}</Label>
        </div>
        {failed && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("导出失败，请重试")}
          </p>
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => setOpen(false)}>
            {uiText("取消")}
          </Button>
          <Button type="button" disabled={disabled} onClick={download}>
            {uiText("下载 vCard (.vcf)")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
