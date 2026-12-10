import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import { api } from "@/lib/api"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"

export function SiteTitleSync() {
  const settings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  React.useEffect(() => {
    document.title = settings.data?.siteTitle || DEFAULT_SITE_TITLE
  }, [settings.data?.siteTitle])
  return null
}
