import * as React from "react"
import { ActionLabel } from "@/components/action-label"
import { adminActionIconClassName } from "@/components/admin-fields"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { toast } from "@/hooks/use-toast"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import { isNewerVersion } from "@/lib/semver"
import { cn } from "@/lib/utils"
import { useQuery } from "@tanstack/react-query"
import { BookOpen, Bug, ExternalLink, GitBranch, Scale, Star } from "lucide-react"

const projectRepositoryUrl = "https://github.com/AL-XJH/blue-mail"
const projectTag = import.meta.env.VITE_APP_VERSION || ""
const projectReleaseUrl = import.meta.env.VITE_RELEASE_URL || `${projectRepositoryUrl}/releases`
const projectRepositorySlug = new URL(projectRepositoryUrl).pathname.replace(/^\/+/, "")
const aboutActionClassName = cn("min-w-0 max-w-full", adminActionIconClassName)

export default function AboutProjectCard() {
  useUiLanguage()
  const announcedVersion = React.useRef<string | undefined>(undefined)

  const latestRelease = useQuery({
    queryKey: ["github", "latest-release"],
    queryFn: async () => {
      const res = await fetch(
        `https://api.github.com/repos/${projectRepositorySlug}/releases/latest`
      )
      if (!res.ok) throw new Error("rate limited or unavailable")
      const payload: unknown = await res.json()
      if (
        !payload ||
        typeof payload !== "object" ||
        typeof (payload as Record<string, unknown>).tag_name !== "string" ||
        typeof (payload as Record<string, unknown>).html_url !== "string"
      ) {
        throw new Error("invalid release response")
      }
      return payload as { tag_name: string; html_url: string }
    },
    enabled: !!projectTag,
    staleTime: 1000 * 60 * 60, // 1 hour
    retry: 1,
  })
  const updateAvailable = React.useMemo(() => {
    if (!projectTag || !latestRelease.data) return false
    return isNewerVersion(latestRelease.data.tag_name, projectTag)
  }, [latestRelease.data])

  const releaseVersion = latestRelease.data?.tag_name
  React.useEffect(() => {
    if (
      !updateAvailable ||
      !latestRelease.isSuccess ||
      latestRelease.fetchStatus !== "idle" ||
      !releaseVersion ||
      announcedVersion.current === releaseVersion
    )
      return
    announcedVersion.current = releaseVersion
    toast({
      title: uiText("发现新版本"),
      description: uiMessage("{0} 已可用，点击版本号查看详情。", [releaseVersion]),
    })
  }, [updateAvailable, latestRelease.isSuccess, latestRelease.fetchStatus, releaseVersion])

  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("我们的项目")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        <div className="flex items-center gap-2 text-xl font-semibold tracking-tight">
          <img src="/blue-mail-logo.svg" alt="" className="size-10" />
          LapisMail
        </div>
        <AboutRow label={uiText("版本")}>
          {projectTag ? (
            <div className="flex flex-wrap items-center gap-2">
              <Button variant="outline" className={aboutActionClassName} asChild>
                <a href={projectReleaseUrl} target="_blank" rel="noreferrer">
                  <ActionLabel icon={GitBranch}>{projectTag}</ActionLabel>
                </a>
              </Button>
              {updateAvailable && latestRelease.data && (
                <Button className="max-w-full" asChild>
                  <a
                    href={
                      safeExternalRedirectUrl(latestRelease.data.html_url, ["github.com"]) ??
                      projectReleaseUrl
                    }
                    target="_blank"
                    rel="noreferrer"
                  >
                    <ExternalLink />
                    <span className="truncate">
                      {uiText("新版本 {0}", [latestRelease.data.tag_name])}
                    </span>
                  </a>
                </Button>
              )}
              {latestRelease.isFetching && (
                <span className="text-xs text-muted-foreground">{uiText("检查更新中...")}</span>
              )}
              {latestRelease.isError && (
                <span role="status" className="text-xs text-muted-foreground">
                  {uiText(latestRelease.data ? "检查更新失败，显示上次结果" : "检查更新失败")}
                </span>
              )}
            </div>
          ) : (
            <Button type="button" variant="outline" className={aboutActionClassName} disabled>
              <ActionLabel icon={GitBranch}>{uiText("未发布版本")}</ActionLabel>
            </Button>
          )}
        </AboutRow>
        <AboutRow label={uiText("字体")}>
          <Button
            asChild
            variant="link"
            className="h-auto max-w-full justify-start p-0 text-left wrap-anywhere whitespace-normal underline"
          >
            <a href="/fonts/misans/LICENSE" download="MiSans-LICENSE.txt">
              {uiText("使用了 MiSans 字体")} · {uiText("下载许可")}
            </a>
          </Button>
        </AboutRow>
        <AboutRow label={uiText("交流")}>
          <div className="flex min-w-0 max-w-full flex-wrap gap-3">
            <Button variant="outline" className={aboutActionClassName} asChild>
              <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
                <ActionLabel icon={GitBranch}>GitHub</ActionLabel>
              </a>
            </Button>
            <Button variant="outline" className={aboutActionClassName} asChild>
              <a href={`${projectRepositoryUrl}/issues`} target="_blank" rel="noreferrer">
                <ActionLabel icon={Bug}>{uiText("问题反馈")}</ActionLabel>
              </a>
            </Button>
          </div>
        </AboutRow>
        <AboutRow label={uiText("支持")}>
          <Button variant="outline" className={aboutActionClassName} asChild>
            <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
              <ActionLabel icon={Star}>{uiText("给项目点 Star")}</ActionLabel>
            </a>
          </Button>
        </AboutRow>
        <AboutRow label={uiText("帮助")}>
          <div className="flex min-w-0 max-w-full flex-wrap gap-3">
            <Button variant="outline" className={aboutActionClassName} asChild>
              <a href={`${projectRepositoryUrl}#readme`} target="_blank" rel="noreferrer">
                <ActionLabel icon={BookOpen}>{uiText("项目文档")}</ActionLabel>
              </a>
            </Button>
            <Button variant="outline" className={aboutActionClassName} asChild>
              <a
                href={`${projectRepositoryUrl}/blob/main/LICENSE`}
                target="_blank"
                rel="noreferrer"
              >
                <ActionLabel icon={Scale}>{uiText("开源协议")}</ActionLabel>
              </a>
            </Button>
          </div>
        </AboutRow>
      </CardContent>
    </Card>
  )
}

function AboutRow({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="grid gap-2 sm:grid-cols-[4.5rem_minmax(0,1fr)] sm:items-center">
      <div className="font-medium text-muted-foreground">{uiText(label)}：</div>
      <div className="min-w-0">{children}</div>
    </div>
  )
}
