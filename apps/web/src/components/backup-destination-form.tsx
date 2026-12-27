import * as React from "react"
import type { BackupDestination, BackupDestinationPayload } from "@/lib/api"
import { uiText } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { DialogFooter } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import { Switch } from "@/components/ui/switch"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const emptyForm = {
  name: "",
  type: "s3" as "s3" | "webdav" | "drive",
  disabled: false,
  endpoint: "",
  region: "auto",
  bucket: "",
  prefix: "",
  pathStyle: true,
  accessKeyId: "",
  secretAccessKey: "",
  sessionToken: "",
  clearSessionToken: false,
  url: "",
  username: "",
  password: "",
}

function formFor(item?: BackupDestination) {
  return {
    ...emptyForm,
    ...(item && { name: item.name, type: item.type, disabled: item.disabled }),
    ...(item?.s3 || {}),
    url: item?.webdav?.url || "",
  }
}

// 草稿及明文凭据只驻留在当前弹窗，关闭或配置版本变化时随表单卸载。
export default function BackupDestinationForm({
  item,
  revision,
  pending,
  error,
  closeEditor,
  onSave,
}: {
  item?: BackupDestination
  revision: string
  pending: boolean
  error: string
  closeEditor: () => void
  onSave: (payload: BackupDestinationPayload) => void
}) {
  const [form, setForm] = React.useState(() => formFor(item))
  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending) return
    const payload: BackupDestinationPayload = {
      revision,
      name: form.name,
      type: form.type,
      disabled: form.disabled,
      ...(form.type === "s3"
        ? {
            s3: {
              endpoint: form.endpoint,
              region: form.region,
              bucket: form.bucket,
              prefix: form.prefix,
              pathStyle: form.pathStyle,
              accessKeyId: form.accessKeyId,
              secretAccessKey: form.secretAccessKey,
              sessionToken: form.sessionToken,
              clearSessionToken: form.clearSessionToken,
            },
          }
        : form.type === "webdav"
          ? { webdav: { url: form.url, username: form.username, password: form.password } }
          : { drive: {} }),
    }
    onSave(payload)
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-2">
        <Label htmlFor="backup-name">{uiText("名称")}</Label>
        <Input
          id="backup-name"
          value={form.name}
          maxLength={128}
          required
          disabled={pending}
          onChange={(e) => setForm({ ...form, name: e.target.value })}
        />
      </div>
      <div className="space-y-2">
        <Label htmlFor="backup-type">{uiText("存储类型")}</Label>
        <Select
          value={form.type}
          disabled={pending || !!item?.id}
          onValueChange={(type: "s3" | "webdav" | "drive") =>
            setForm({ ...emptyForm, name: form.name, type })
          }
        >
          <SelectTrigger id="backup-type">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="s3">{"S3"}</SelectItem>
            <SelectItem value="webdav">{"WebDAV"}</SelectItem>
            <SelectItem value="drive">{"Google Drive"}</SelectItem>
          </SelectContent>
        </Select>
      </div>
      {item?.id && form.type !== "drive" && (
        <div role="status" className="rounded-md bg-muted/60 p-3 text-sm">
          {uiText("凭据留空以保留；更换地址需重新填写，更新密钥对会清除旧会话令牌")}
        </div>
      )}
      {form.type === "s3" ? (
        <>
          <div className="space-y-2">
            <Label htmlFor="backup-endpoint">{uiText("S3 端点")}</Label>
            <Input
              id="backup-endpoint"
              value={form.endpoint}
              type="url"
              required
              disabled={pending}
              onChange={(e) => setForm({ ...form, endpoint: e.target.value })}
            />
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-2">
              <Label htmlFor="backup-region">{uiText("区域")}</Label>
              <Input
                id="backup-region"
                value={form.region}
                required
                disabled={pending}
                onChange={(e) => setForm({ ...form, region: e.target.value })}
              />
            </div>
            <div className="space-y-2">
              <Label htmlFor="backup-bucket">{uiText("存储桶")}</Label>
              <Input
                id="backup-bucket"
                value={form.bucket}
                required
                disabled={pending}
                onChange={(e) => setForm({ ...form, bucket: e.target.value })}
              />
            </div>
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-prefix">{uiText("对象前缀")}</Label>
            <Input
              id="backup-prefix"
              value={form.prefix}
              disabled={pending}
              onChange={(e) => setForm({ ...form, prefix: e.target.value })}
            />
          </div>
          <div className="flex items-center gap-3">
            <Switch
              id="backup-path-style"
              checked={form.pathStyle}
              disabled={pending}
              onCheckedChange={(pathStyle) => setForm({ ...form, pathStyle })}
            />
            <Label htmlFor="backup-path-style">{uiText("路径式寻址")}</Label>
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-access-key">{uiText("访问密钥 ID")}</Label>
            <PasswordInput
              id="backup-access-key"
              value={form.accessKeyId}
              maxLength={8192}
              autoComplete="new-password"
              required={!item?.id}
              disabled={pending}
              onChange={(e) => setForm({ ...form, accessKeyId: e.target.value })}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-secret-key">{uiText("访问密钥 Secret")}</Label>
            <PasswordInput
              id="backup-secret-key"
              value={form.secretAccessKey}
              maxLength={8192}
              autoComplete="new-password"
              required={!item?.id}
              disabled={pending}
              onChange={(e) => setForm({ ...form, secretAccessKey: e.target.value })}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-session-token">{uiText("会话令牌（可选）")}</Label>
            <PasswordInput
              id="backup-session-token"
              value={form.sessionToken}
              maxLength={8192}
              autoComplete="new-password"
              disabled={pending || form.clearSessionToken}
              onChange={(e) => setForm({ ...form, sessionToken: e.target.value })}
            />
          </div>
          {item?.id && (
            <div className="flex items-center gap-3">
              <Switch
                id="backup-clear-token"
                checked={form.clearSessionToken}
                disabled={pending}
                onCheckedChange={(clearSessionToken) =>
                  setForm({ ...form, clearSessionToken, sessionToken: "" })
                }
              />
              <Label htmlFor="backup-clear-token">{uiText("清除已保存的会话令牌")}</Label>
            </div>
          )}
        </>
      ) : form.type === "webdav" ? (
        <>
          <div className="space-y-2">
            <Label htmlFor="backup-dav-url">{uiText("WebDAV 目录地址")}</Label>
            <Input
              id="backup-dav-url"
              value={form.url}
              type="url"
              required
              disabled={pending}
              onChange={(e) => setForm({ ...form, url: e.target.value })}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-username">{uiText("用户名")}</Label>
            <PasswordInput
              id="backup-username"
              value={form.username}
              maxLength={8192}
              autoComplete="new-password"
              required={!item?.id}
              disabled={pending}
              onChange={(e) => setForm({ ...form, username: e.target.value })}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="backup-password">{uiText("密码")}</Label>
            <PasswordInput
              id="backup-password"
              value={form.password}
              maxLength={8192}
              autoComplete="new-password"
              required={!item?.id}
              disabled={pending}
              onChange={(e) => setForm({ ...form, password: e.target.value })}
            />
          </div>
        </>
      ) : (
        <div role="status" className="rounded-md bg-muted/60 p-3 text-sm">
          {uiText("保存地点后通过 Google OAuth 授权；无需填写网盘密码、令牌或文件夹 ID")}
        </div>
      )}
      {error && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(error)}
        </div>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" disabled={pending} onClick={closeEditor}>
          {uiText("取消")}
        </Button>
        <Button type="submit" disabled={pending}>
          {uiText(pending ? "处理中..." : "保存")}
        </Button>
      </DialogFooter>
    </form>
  )
}
