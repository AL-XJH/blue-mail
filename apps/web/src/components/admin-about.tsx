import * as React from "react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { toast } from "@/hooks/use-toast"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import { isNewerVersion } from "@/lib/semver"
import { useQuery } from "@tanstack/react-query"
import { BookOpen, Bug, ExternalLink, GitBranch, Scale, Star } from "lucide-react"

const projectRepositoryUrl = "https://github.com/AL-XJH/blue-mail"
const projectTag = import.meta.env.VITE_APP_VERSION || ""
const projectReleaseUrl = import.meta.env.VITE_RELEASE_URL || `${projectRepositoryUrl}/releases`
const projectRepositorySlug = new URL(projectRepositoryUrl).pathname.replace(/^\/+/, "")

export default function AboutProjectCard() {
  useUiLanguage()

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

  React.useEffect(() => {
    if (updateAvailable && latestRelease.data) {
      toast({
        title: uiText("发现新版本"),
        description: uiMessage("{0} 已可用，点击版本号查看详情。", [latestRelease.data.tag_name]),
      })
    }
    // Only toast once on mount
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [updateAvailable])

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
              <Button type="button" variant="outline" className="justify-start font-normal" asChild>
                <a href={projectReleaseUrl} target="_blank" rel="noreferrer">
                  <GitBranch className="h-4 w-4 text-primary" />
                  {projectTag}
                </a>
              </Button>
              {updateAvailable && latestRelease.data && (
                <Button type="button" variant="default" className="font-normal" asChild>
                  <a
                    href={
                      safeExternalRedirectUrl(latestRelease.data.html_url, ["github.com"]) ??
                      projectReleaseUrl
                    }
                    target="_blank"
                    rel="noreferrer"
                  >
                    <ExternalLink className="h-4 w-4" />
                    {uiText("新版本 {0}", [latestRelease.data.tag_name])}
                  </a>
                </Button>
              )}
              {latestRelease.isLoading && (
                <span className="text-xs text-muted-foreground">{uiText("检查更新中...")}</span>
              )}
            </div>
          ) : (
            <Button type="button" variant="outline" className="justify-start font-normal" disabled>
              <GitBranch className="h-4 w-4 text-muted-foreground" />
              {uiText("未发布版本")}
            </Button>
          )}
        </AboutRow>
        <AboutRow label={uiText("字体")}>
          <a
            className="text-brand-strong underline underline-offset-4"
            href="/fonts/misans/LICENSE"
            download="MiSans-LICENSE.txt"
          >
            {uiText("使用了 MiSans 字体")} · {uiText("下载许可")}
          </a>
        </AboutRow>
        <AboutRow label={uiText("交流")}>
          <div className="flex flex-wrap gap-3">
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
                <GitBranch className="h-4 w-4" />
                GitHub
              </a>
            </Button>
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={`${projectRepositoryUrl}/issues`} target="_blank" rel="noreferrer">
                <Bug className="h-4 w-4 text-muted-foreground" />
                {uiText("问题反馈")}
              </a>
            </Button>
          </div>
        </AboutRow>
        <AboutRow label={uiText("支持")}>
          <Button type="button" variant="outline" className="justify-start font-normal" asChild>
            <a href={projectRepositoryUrl} target="_blank" rel="noreferrer">
              <Star className="h-4 w-4 mail-star-color" />
              {uiText("给项目点 Star")}
            </a>
          </Button>
        </AboutRow>
        <AboutRow label={uiText("帮助")}>
          <div className="flex flex-wrap gap-3">
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a href={`${projectRepositoryUrl}#readme`} target="_blank" rel="noreferrer">
                <BookOpen className="h-4 w-4 text-primary" />
                {uiText("项目文档")}
              </a>
            </Button>
            <Button type="button" variant="outline" className="justify-start font-normal" asChild>
              <a
                href={`${projectRepositoryUrl}/blob/main/LICENSE`}
                target="_blank"
                rel="noreferrer"
              >
                <Scale className="h-4 w-4 text-success-strong dark:text-success" />
                {uiText("开源协议")}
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
