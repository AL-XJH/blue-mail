import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import {
  Check,
  Copy,
  Download,
  PencilLine,
  RotateCcw,
  Save,
  Search,
  SlidersHorizontal,
  Trash2,
  Upload,
  X,
} from "lucide-react"
import { type Contact as AddressBookContact } from "@/lib/api"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { contactProblems } from "@/lib/profile-contact-input"
import { sameContact } from "@/lib/profile-contact"
import { searchCaseFold } from "@/lib/text-matcher"
import { contactsToVCard, singleLineContactName } from "@/lib/contact-vcard"
import { createDialogModule } from "@/lib/dialog-module"
import { cn } from "@/lib/utils"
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
import {
  Field,
  EmptyState,
  ProfileRetryAlert,
  profileActionIconClassName,
} from "@/components/profile-fields"

const ContactImport = createDialogModule(
  () => import("@/components/profile-contact-import"),
  "导入联系人"
)
const contactsPerPage = 50
// 名册更新会替换数组并沿用未改联系人对象，按对象复用备注等较长的搜索文本。
const contactSearchText = new WeakMap<AddressBookContact, string>()
function searchableContact(item: AddressBookContact) {
  let text = contactSearchText.get(item)
  if (text === undefined) {
    text = searchCaseFold([item.name, item.email, item.note].join(" "))
    contactSearchText.set(item, text)
  }
  return text
}

export default function ContactsSection({
  items,
  loading,
  paused = false,
  failed,
  onRetry,
  onSave,
  onDelete,
  onCopy,
  pending,
  savingForm,
}: {
  items: AddressBookContact[]
  loading: boolean
  paused?: boolean
  failed: boolean
  onRetry: () => void
  onSave: (form: FormData, previous: AddressBookContact | null) => Promise<boolean>
  onDelete: (previous: AddressBookContact) => Promise<boolean>
  onCopy: (text: string) => void
  pending: boolean
  savingForm?: "create" | "edit"
}) {
  useUiLanguage()

  const [importing, setImporting] = React.useState(false)
  const [search, setSearch] = React.useState("")
  const [page, setPage] = React.useState(1)
  const [onlySelected, setOnlySelected] = React.useState(false)
  const searchInput = React.useRef<HTMLInputElement>(null)
  function changeSearch(value: string) {
    setSearch(value)
    setPage(1)
  }
  // 空搜索及批量导入无需构建整本索引；实际搜索期间只处理变化的联系人。
  const query = searchCaseFold(search.trim())
  const searching = !!query
  // 只复用同一目录中完整的小结果；清空、切换模式或换目录即可释放。
  const recentMatches = React.useMemo(
    () =>
      searching && !onlySelected && items.length
        ? new Map<string, AddressBookContact[]>()
        : undefined,
    [items, searching, onlySelected]
  )
  const searchText = React.useMemo(
    () => (searching ? items.map(searchableContact) : []),
    [items, searching]
  )
  // 分词前的首尾空白及等价大小写不改变结果，保留匹配和已选交集的引用。
  const terms = React.useMemo(() => (query ? query.split(/\s+/) : []), [query])
  const firstTerm = terms.length > 1 ? terms[0] : undefined
  const firstMatches = React.useMemo(() => {
    if (firstTerm === undefined) return
    const matches: number[] = []
    for (let i = 0; i < items.length; i++) {
      if (searchText[i].includes(firstTerm)) matches.push(i)
    }
    return matches
  }, [items, searchText, firstTerm])
  const matches = React.useMemo(() => {
    if (!terms.length) return items
    const cacheable = !onlySelected && terms.length === 1 && query.length <= 64
    const cached = cacheable ? recentMatches?.get(query) : undefined
    if (cached && recentMatches) {
      recentMatches.delete(query)
      recentMatches.set(query, cached)
      return cached
    }
    let result: AddressBookContact[]
    if (firstMatches) {
      const rest = terms.slice(1)
      result = firstMatches
        .filter((index) => rest.every((term) => searchText[index].includes(term)))
        .map((index) => items[index])
    } else
      result = items.filter((_, index) => terms.every((term) => searchText[index].includes(term)))
    if (cacheable && recentMatches && result.length <= 128) {
      if (recentMatches.size >= 4) recentMatches.delete(recentMatches.keys().next().value!)
      recentMatches.set(query, result)
    }
    return result
  }, [items, terms, query, searchText, firstMatches, onlySelected, recentMatches])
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
  const reviewing = onlySelected && selected.length > 0
  React.useEffect(() => {
    if (!selected.length) setOnlySelected(false)
  }, [selected.length])
  const selectedMatches = React.useMemo(() => {
    if (matches === items) return selected
    if (selected.length === items.length) return matches
    return selected.length ? matches.filter((item) => selectedIds.has(item.id)) : []
  }, [matches, items, selected, selectedIds])
  const visible = reviewing ? selectedMatches : matches
  const pages = Math.max(1, Math.ceil(visible.length / contactsPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * contactsPerPage
  const pageItems = visible.slice(start, start + contactsPerPage)
  const allMatched = selectedMatches.length === matches.length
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
  const selectionList = React.useRef<HTMLDivElement>(null)
  const selectionFocus = React.useRef<{ source: HTMLElement; nextId?: string } | null>(null)
  React.useLayoutEffect(() => {
    const request = selectionFocus.current
    selectionFocus.current = null
    if (!request || request.source.isConnected) return
    if (document.activeElement && document.activeElement !== document.body) return
    const next = Array.from(
      selectionList.current?.querySelectorAll<HTMLElement>("[data-contact-id]") ?? []
    ).find((element) => element.dataset.contactId === request.nextId)
    const target = next ?? document.getElementById(selectPageId) ?? searchInput.current
    target?.focus()
  }, [selectedIds, visible, currentPage, selectPageId])
  const actionsDisabled = loading || failed || pending
  // 删除末页最后一项时回到上一页，后续新增联系人也保留当前页。
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])
  const [editing, setEditing] = React.useState<AddressBookContact | null>(null)
  const editTrigger = React.useRef<HTMLElement | null>(null)
  const openContactEditor = React.useCallback(
    (item: AddressBookContact, trigger: HTMLButtonElement) => {
      editTrigger.current = trigger
      setEditing(item)
    },
    []
  )
  const contactsByEmail = React.useMemo(
    () => new Map(items.map((item) => [item.email.toLowerCase(), item])),
    [items]
  )
  const latest = editing ? contactsByEmail.get(editing.email.toLowerCase()) : undefined
  const editConflict = !!editing && !sameContact(latest, editing)
  const saving = React.useRef(false)
  async function submitContact(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (saving.current || actionsDisabled || editConflict) return
    const form = event.currentTarget
    const data = new FormData(form)
    // 服务端按邮箱地址更新联系人。修改地址会创建另一条记录。
    if (editing) {
      data.set("email", editing.email)
    } else {
      // 新增与更新共用同一个接口。即使浏览器自动填充未触发 change，也不能静默覆盖已有备注。
      const existing = contactsByEmail.get(
        String(data.get("email") || "")
          .trim()
          .toLowerCase()
      )
      if (existing) {
        editTrigger.current =
          document.activeElement instanceof HTMLElement ? document.activeElement : null
        setEditing(existing)
        return
      }
    }
    saving.current = true
    try {
      if (await onSave(data, editing)) {
        if (editing) setEditing(null)
        else form.reset()
      }
    } finally {
      saving.current = false
    }
  }
  const [deleteTargetId, setDeleteTargetId] = React.useState("")
  const [removing, setRemoving] = React.useState<AddressBookContact | null>(null)
  const deleteConflict =
    !!removing && !sameContact(contactsByEmail.get(removing.email.toLowerCase()), removing)
  async function removeContact() {
    if (!removing || deleteTargetId || actionsDisabled || deleteConflict) return
    setDeleteTargetId(removing.id)
    try {
      if (await onDelete(removing)) setRemoving(null)
    } finally {
      setDeleteTargetId("")
    }
  }
  return (
    <div className="grid grid-cols-1 gap-6 lg:grid-cols-[380px_minmax(0,1fr)]">
      <Card className="min-w-0">
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CardTitle>{uiText("新增联系人")}</CardTitle>
            <Dialog open={importing} onOpenChange={setImporting}>
              <DialogTrigger asChild>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                  disabled={actionsDisabled}
                >
                  <ActionLabel icon={Upload}>{uiText("导入 vCard")}</ActionLabel>
                </Button>
              </DialogTrigger>
              {importing && (
                <React.Suspense
                  fallback={
                    <DialogContent aria-describedby={undefined}>
                      <DialogTitle>{uiText("加载中...")}</DialogTitle>
                    </DialogContent>
                  }
                >
                  <ContactImport
                    directory={contactsByEmail}
                    disabled={actionsDisabled}
                    onClose={() => setImporting(false)}
                  />
                </React.Suspense>
              )}
            </Dialog>
          </div>
        </CardHeader>
        <CardContent>
          <ContactForm
            pending={pending}
            saving={savingForm === "create"}
            onSubmit={submitContact}
            contactsByEmail={contactsByEmail}
            checking={loading}
            paused={paused}
            checkFailed={failed}
            onRetry={onRetry}
          />
        </CardContent>
      </Card>
      <Card className="min-w-0">
        <CardHeader>
          <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2">
            <CardTitle>{uiText("联系人列表")}</CardTitle>
            <span
              role="status"
              className="ml-auto min-w-0 max-w-full wrap-anywhere text-xs tabular-nums text-muted-foreground"
            >
              {paused
                ? uiText("网络连接已断开，联网后将继续核对联系人。")
                : loading
                  ? uiText("加载中...")
                  : !failed &&
                    uiText(reviewing ? "已选联系人 {0} / {1} 人" : "{0} / {1} 人", [
                      visible.length,
                      reviewing ? selected.length : items.length,
                    ])}
            </span>
            <ExportContacts
              key={selected.length ? "selected" : "all"}
              items={selected.length ? selected : matches}
              selected={!!selected.length}
              filtered={!!search.trim()}
              disabled={actionsDisabled || (!selected.length && !matches.length)}
            />
          </div>
          <div className="group/search relative">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
            />
            <Input
              ref={searchInput}
              type="search"
              className="px-9 [&::-webkit-search-cancel-button]:hidden"
              aria-label={uiText("搜索联系人")}
              placeholder={uiText(reviewing ? "在已选联系人中搜索" : "搜索姓名、邮箱或备注")}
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
                className="absolute right-0 top-0"
                aria-label={uiText("清空搜索")}
                onClick={() => {
                  changeSearch("")
                  searchInput.current?.focus()
                }}
              >
                <X aria-hidden="true" />
              </Button>
            )}
          </div>
        </CardHeader>
        <CardContent
          ref={selectionList}
          className="space-y-2"
          onClickCapture={(event) => {
            if (!reviewing || !(event.target instanceof Element)) return
            const source = event.target.closest<HTMLElement>("[data-contact-id]")
            if (
              document.activeElement !== source ||
              source?.getAttribute("aria-checked") !== "true"
            )
              return
            const index = visible.findIndex((item) => item.id === source.dataset.contactId)
            if (index < 0) return
            selectionFocus.current = {
              source,
              nextId: (visible[index + 1] ?? visible[index - 1])?.id,
            }
          }}
        >
          {failed && (
            <ProfileRetryAlert aria-busy={loading} disabled={loading} onRetry={onRetry}>
              {uiText("联系人加载失败")}
            </ProfileRetryAlert>
          )}
          {(pageItems.length > 0 || selected.length > 0) && (
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 px-3">
              {pageItems.length > 0 && (
                <>
                  <div className="flex min-w-0 max-w-full items-center gap-2">
                    <Checkbox
                      id={selectPageId}
                      disabled={actionsDisabled}
                      checked={
                        pageSelected === 0
                          ? false
                          : pageSelected === pageItems.length
                            ? true
                            : "indeterminate"
                      }
                      onCheckedChange={(value) => selectContacts(pageItems, value === true)}
                    />
                    <Label htmlFor={selectPageId} className="min-w-0 wrap-anywhere text-xs">
                      {uiText(reviewing ? "取消选择本页" : "全选本页")}
                    </Label>
                  </div>
                  {!reviewing && pages > 1 && (
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                      disabled={actionsDisabled}
                      onClick={() => selectContacts(matches, !allMatched)}
                    >
                      <ActionLabel icon={allMatched ? X : Check}>
                        {uiText(allMatched ? "取消选择全部匹配（{0}）" : "选择全部匹配（{0}）", [
                          matches.length,
                        ])}
                      </ActionLabel>
                    </Button>
                  )}
                </>
              )}
              {selected.length > 0 && (
                <>
                  <Button
                    type="button"
                    size="sm"
                    variant={reviewing ? "secondary" : "ghost"}
                    className={cn(
                      "min-w-0 max-w-full forced-colors:aria-pressed:underline",
                      profileActionIconClassName
                    )}
                    aria-pressed={reviewing}
                    onClick={() => {
                      setOnlySelected(!reviewing)
                      setPage(1)
                    }}
                  >
                    <ActionLabel icon={SlidersHorizontal}>{uiText("只看已选")}</ActionLabel>
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className={cn("ml-auto min-w-0 max-w-full", profileActionIconClassName)}
                    disabled={actionsDisabled}
                    onClick={() => onCopy(selectedEmails)}
                  >
                    <ActionLabel icon={Copy}>
                      {uiText("复制已选邮箱（{0}）", [selected.length])}
                    </ActionLabel>
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                    onClick={() => setSelectedIds(new Set())}
                  >
                    <ActionLabel icon={X}>{uiText("清空选择")}</ActionLabel>
                  </Button>
                  {selected.length > selectedMatches.length && (
                    <p role="status" className="w-full wrap-anywhere text-xs text-muted-foreground">
                      {uiText("复制和导出将包含搜索结果之外的 {0} 位已选联系人。", [
                        selected.length - selectedMatches.length,
                      ])}
                    </p>
                  )}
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
                totalItems={visible.length}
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
              pending={actionsDisabled}
              onCopy={onCopy}
              onEdit={openContactEditor}
              onRemove={setRemoving}
            />
          ))}
          {!loading && !failed && visible.length === 0 && (
            <EmptyState
              text={uiText(
                reviewing
                  ? "已选联系人中没有匹配项"
                  : items.length
                    ? "没有匹配的联系人"
                    : "暂无联系人"
              )}
            />
          )}
        </CardContent>
      </Card>
      <Dialog
        open={!!editing}
        onOpenChange={(open) => {
          if (!open && !saving.current) setEditing(null)
        }}
      >
        <DialogContent
          closeDisabled={pending}
          aria-busy={pending}
          aria-describedby={undefined}
          onCloseAutoFocus={(event) => {
            const trigger = editTrigger.current
            editTrigger.current = null
            event.preventDefault()
            const target =
              trigger?.isConnected && !trigger.matches(":disabled") ? trigger : searchInput.current
            target?.focus({ preventScroll: true })
          }}
        >
          <DialogHeader>
            <DialogTitle>{uiText("编辑联系人")}</DialogTitle>
          </DialogHeader>
          {editConflict && !pending && !loading && !failed && (
            <div role="alert" className="space-y-1 wrap-anywhere text-sm text-muted-foreground">
              {latest ? (
                <>
                  <p>{uiText("联系人已变化。继续编辑时将保留你修改的字段，其余使用最新值。")}</p>
                  <p>{uiText("最新姓名：{0}", [latest.name])}</p>
                  <p className="max-h-24 overflow-auto whitespace-pre-wrap">
                    {uiText("最新备注：{0}", [latest.note || "无"])}
                  </p>
                  {latest.id === editing?.id && latest.createdAt === editing.createdAt ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className={cn("max-w-full", profileActionIconClassName)}
                      onClick={() => setEditing(latest)}
                    >
                      <ActionLabel icon={PencilLine}>{uiText("已核对，继续编辑")}</ActionLabel>
                    </Button>
                  ) : (
                    <p>{uiText("此邮箱已重新添加，请关闭后重新打开联系人。")}</p>
                  )}
                </>
              ) : (
                uiText("该联系人已不存在，请复制需要保留的内容后关闭。")
              )}
            </div>
          )}
          {editing && (
            <ContactForm
              key={editing.id}
              item={editing}
              checking={loading}
              paused={paused}
              checkFailed={failed}
              onRetry={onRetry}
              conflict={editConflict}
              pending={pending}
              saving={savingForm === "edit"}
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
          failed
            ? "联系人加载失败，请取消并重试。"
            : deleteConflict && !deleteTargetId
              ? "联系人已变化或已删除，请取消后重新核对。"
              : removing
                ? uiMessage("{0} 将从联系人列表中移除。", [removing.email])
                : undefined
        }
        confirmText="删除联系人"
        destructive
        pending={!!deleteTargetId}
        confirmDisabled={actionsDisabled || deleteConflict}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        onConfirm={() => void removeContact()}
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
  onEdit: (item: AddressBookContact, trigger: HTMLButtonElement) => void
  onRemove: (item: AddressBookContact) => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-lg bg-muted/40 p-3 transition-colors has-[[aria-checked=true]]:bg-accent">
      <div className="flex min-w-0 grow basis-40 items-center gap-2">
        <Checkbox
          data-contact-id={item.id}
          checked={selected}
          disabled={pending}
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
      </div>
      <ContactActions
        item={item}
        pending={pending}
        onCopy={onCopy}
        onEdit={onEdit}
        onRemove={onRemove}
      />
    </div>
  )
})

// 选择仅影响行和复选框。操作读取联系人、可用状态和当前回调，独立响应语言变化。
const ContactActions = React.memo(function ContactActions({
  item,
  pending,
  onCopy,
  onEdit,
  onRemove,
}: {
  item: AddressBookContact
  pending: boolean
  onCopy: (text: string) => void
  onEdit: (item: AddressBookContact, trigger: HTMLButtonElement) => void
  onRemove: (item: AddressBookContact) => void
}) {
  useUiLanguage()
  return (
    <div className="ml-auto flex min-w-0 flex-wrap gap-1">
      <Button
        variant="ghost"
        size="icon"
        className="size-8"
        aria-label={uiText("复制邮箱 {0}", [item.email])}
        onClick={() => onCopy(item.email)}
      >
        <Copy aria-hidden="true" />
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="icon"
        className="size-8"
        aria-label={uiText("编辑联系人 {0}", [item.email])}
        disabled={pending}
        onClick={(event) => onEdit(item, event.currentTarget)}
      >
        <PencilLine aria-hidden="true" />
      </Button>
      <Button
        variant="destructive"
        size="icon"
        className="size-8"
        aria-label={uiText("删除联系人 {0}", [item.email])}
        disabled={pending}
        onClick={() => onRemove(item)}
      >
        <Trash2 aria-hidden="true" />
      </Button>
    </div>
  )
})

function ContactForm({
  item,
  pending,
  saving,
  onSubmit,
  onCancel,
  contactsByEmail,
  checking,
  paused,
  checkFailed,
  conflict,
  onRetry,
}: {
  item?: AddressBookContact
  pending: boolean
  saving: boolean
  onSubmit: (event: React.FormEvent<HTMLFormElement>) => void
  onCancel?: () => void
  contactsByEmail?: Map<string, AddressBookContact>
  checking?: boolean
  paused?: boolean
  checkFailed?: boolean
  conflict?: boolean
  onRetry?: () => void
}) {
  // 只记录用户改过的字段，核对新版本后其余字段自动跟随原记录。
  const [nameDraft, setNameDraft] = React.useState<string>()
  const [noteDraft, setNoteDraft] = React.useState<string>()
  const [address, setAddress] = React.useState("")
  const existing = contactsByEmail?.get(address)
  const hintId = React.useId()
  const nameId = React.useId()
  const noteId = React.useId()
  const name = nameDraft ?? item?.name ?? ""
  const note = noteDraft ?? item?.note ?? ""
  const problems = contactProblems({ name, note, email: item?.email ?? address })
  // 重复邮箱只打开原记录，新增草稿的姓名和备注不会用于该次提交。
  const invalid = !existing && !!(problems.name || problems.note || (address && problems.email))
  return (
    <form
      onSubmit={(event) => {
        if (invalid) event.preventDefault()
        else onSubmit(event)
      }}
      onReset={() => {
        setAddress("")
        setNameDraft(undefined)
        setNoteDraft(undefined)
      }}
    >
      <fieldset className="min-w-0 space-y-4" disabled={pending}>
        <Field label={uiText("姓名")}>
          <Input
            name="name"
            value={name}
            aria-invalid={!!problems.name}
            aria-describedby={problems.name ? nameId : undefined}
            onChange={({ currentTarget: { value } }) => {
              const next = singleLineContactName(value)
              setNameDraft(next === item?.name ? undefined : next)
            }}
            placeholder={uiText("张三")}
          />
        </Field>
        {problems.name && (
          <p id={nameId} role="alert" className="text-sm text-destructive">
            {uiText(problems.name)}
          </p>
        )}
        <Field label={uiText(item ? "邮箱（不可更改）" : "邮箱")}>
          <Input
            name="email"
            type="email"
            defaultValue={item?.email}
            readOnly={!!item}
            onChange={(event) => setAddress(event.currentTarget.value.trim().toLowerCase())}
            aria-invalid={!!address && !!problems.email}
            aria-describedby={existing || (address && problems.email) ? hintId : undefined}
            required
          />
        </Field>
        {!existing && address && problems.email && (
          <p id={hintId} role="alert" className="text-sm text-destructive">
            {uiText(problems.email)}
          </p>
        )}
        {existing && (
          <p id={hintId} role="status" className="wrap-anywhere text-sm text-muted-foreground">
            {uiText("该邮箱已属于联系人「{0}」。请打开原记录编辑，当前填写的内容将保留。", [
              existing.name,
            ])}
          </p>
        )}
        <Field label={uiText("备注")}>
          <Textarea
            name="note"
            value={note}
            aria-invalid={!!problems.note}
            aria-describedby={problems.note ? noteId : undefined}
            rows={2}
            onChange={({ currentTarget: { value } }) =>
              setNoteDraft(value === item?.note?.replace(/\r\n?/g, "\n") ? undefined : value)
            }
          />
        </Field>
        {problems.note && (
          <p id={noteId} role="alert" className="text-sm text-destructive">
            {uiText(problems.note)}
          </p>
        )}
        <div className="flex min-w-0 flex-wrap justify-end gap-2 [&>button]:min-w-0 [&>button]:max-w-full">
          {onCancel && (
            <Button
              type="button"
              variant="outline"
              className={profileActionIconClassName}
              onClick={onCancel}
            >
              <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
            </Button>
          )}
          {checkFailed && !checking ? (
            <Button
              type="button"
              variant="outline"
              className={cn(profileActionIconClassName, !item && "w-full")}
              onClick={onRetry}
            >
              <ActionLabel icon={RotateCcw}>{uiText("无法核对邮箱，重新加载联系人")}</ActionLabel>
            </Button>
          ) : (
            <Button
              type="submit"
              disabled={checking || conflict || invalid}
              className={item ? undefined : "w-full"}
            >
              <ActionLabel
                icon={existing ? PencilLine : Save}
                pendingText={
                  saving
                    ? uiText("保存中...")
                    : checking && !paused
                      ? uiText("正在核对邮箱…")
                      : undefined
                }
              >
                {uiText(
                  paused
                    ? "等待网络恢复…"
                    : existing
                      ? "编辑已有联系人"
                      : item
                        ? "保存修改"
                        : "保存联系人"
                )}
              </ActionLabel>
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
  const [reviewed, setReviewed] = React.useState<AddressBookContact[] | null>(null)
  const changed =
    !!reviewed &&
    reviewed !== items &&
    (reviewed.length !== items.length ||
      reviewed.some((item, index) => !sameContact(items[index], item)))
  const [includeNotes, setIncludeNotes] = React.useState(false)
  const [failed, setFailed] = React.useState(false)
  const notesId = React.useId()
  function review(next: boolean) {
    setIncludeNotes(false)
    setFailed(false)
    setReviewed(next ? items : null)
  }
  function download() {
    if (!reviewed || changed || disabled) return
    try {
      const file = new Blob([contactsToVCard(reviewed, includeNotes)], {
        type: "text/vcard;charset=utf-8",
      })
      const link = document.createElement("a")
      const url = URL.createObjectURL(file)
      window.setTimeout(() => URL.revokeObjectURL(url), 30_000)
      link.href = url
      link.download = "LapisMail-contacts.vcf"
      link.click()
      review(false)
    } catch {
      setFailed(true)
    }
  }
  return (
    <Dialog open={!!reviewed} onOpenChange={review}>
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className={cn("min-w-0 max-w-full", profileActionIconClassName)}
          disabled={disabled}
        >
          <ActionLabel icon={Download}>{uiText(selected ? "导出已选" : "导出")}</ActionLabel>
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
        {changed && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("联系人或备注已变化，请重新核对导出范围。")}
          </p>
        )}
        {reviewed && (
          <details className="min-w-0 text-sm">
            <summary className="cursor-pointer">{uiText("查看导出邮箱")}</summary>
            <p className="mt-2 max-h-32 overflow-auto wrap-anywhere select-text text-muted-foreground">
              {items.map((item) => item.email).join(", ")}
            </p>
          </details>
        )}
        <div className="flex items-center gap-2">
          <Checkbox
            id={notesId}
            checked={includeNotes && !changed}
            disabled={changed || disabled}
            onCheckedChange={(value) => setIncludeNotes(value === true)}
          />
          <Label htmlFor={notesId}>{uiText("同时导出备注")}</Label>
        </div>
        {failed && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("导出失败，请重试")}
          </p>
        )}
        <DialogFooter className="[&>button]:min-w-0">
          <Button
            type="button"
            variant="outline"
            className={profileActionIconClassName}
            onClick={() => review(false)}
          >
            <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
          </Button>
          {changed ? (
            <Button type="button" disabled={disabled} onClick={() => review(true)}>
              <ActionLabel icon={Check}>{uiText("重新核对")}</ActionLabel>
            </Button>
          ) : (
            <Button type="button" disabled={disabled} onClick={download}>
              <ActionLabel icon={Download}>{uiText("下载 vCard (.vcf)")}</ActionLabel>
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
