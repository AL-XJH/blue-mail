import React from "react"
import ReactDOM from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { Navigate, RouterProvider, createBrowserRouter, useLocation } from "react-router-dom"
import { Toaster } from "@/components/ui/toaster"
import { LanguageDomSync, getInitialLanguage, translateUiText } from "@/lib/language"
import { InputModalitySync } from "@/components/input-modality-sync"
import { SiteTitleSync } from "@/components/site-title-sync"
import { persistQueryCache, restoreQueryCache } from "@/lib/query-cache"
import { setUnauthorizedHandler } from "@/lib/api"
import { ApiError } from "@/lib/ui-errors"
import { ProtectedLayout } from "@/components/protected-layout"
import { RootErrorBoundary, RouteErrorPage } from "@/components/route-error-page"
import { AdminOnly } from "@/components/admin-only"
import "./index.css"

const LoginPage = React.lazy(() =>
  import("@/pages/login").then((module) => ({ default: module.LoginPage }))
)
const RegisterPage = React.lazy(() =>
  import("@/pages/register").then((module) => ({ default: module.RegisterPage }))
)
const MailPage = React.lazy(() =>
  import("@/pages/mail").then((module) => ({ default: module.MailPage }))
)
const AdminPage = React.lazy(() =>
  import("@/pages/admin").then((module) => ({ default: module.AdminPage }))
)
const ProfilePage = React.lazy(() =>
  import("@/pages/profile").then((module) => ({ default: module.ProfilePage }))
)
const NotFoundPage = React.lazy(() =>
  import("@/pages/not-found").then((module) => ({ default: module.NotFoundPage }))
)
const MiniAppPage = React.lazy(() =>
  import("@/pages/miniapp").then((module) => ({ default: module.MiniAppPage }))
)

function lazyPage(element: React.ReactNode) {
  return (
    <React.Suspense
      fallback={
        <div
          role="status"
          aria-live="polite"
          aria-busy="true"
          className="flex min-h-screen items-center justify-center bg-background text-sm text-muted-foreground"
        >
          {translateUiText("加载中…", getInitialLanguage())}
        </div>
      }
    >
      {element}
    </React.Suspense>
  )
}

// 旧的 /mail 深链（书签、通知）带 mailboxId/messageId 查询参数，重定向时必须保留。
function RedirectToRoot() {
  const location = useLocation()
  return <Navigate to={{ pathname: "/", search: location.search, hash: location.hash }} replace />
}

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: false,
      staleTime: 10_000,
      // 4xx 是确定性失败（如无效搜索），重试只会让旧的 placeholder 列表多挂几秒。
      retry: (failureCount, error) =>
        !(
          error instanceof ApiError &&
          (error.status === 0 || (error.status >= 400 && error.status < 500))
        ) && failureCount < 3,
    },
  },
})
// 必须在第一次渲染前 hydrate，否则还是会先闪一下骨架屏
setUnauthorizedHandler(() => {
  // 只清内存态；持久化快照由 expireAuthSession 的 finally 统一清理（见 lib/auth-session.ts）。
  queryClient.clear()
})
restoreQueryCache(queryClient)
persistQueryCache(queryClient)
const router = createBrowserRouter([
  {
    // 无路径的父路由只负责兜住子路由的渲染错误：懒加载分块失效时
    // React Router 默认会显示英文错误页，用户没有任何恢复入口。
    errorElement: <RouteErrorPage />,
    children: [
      { path: "/login", element: lazyPage(<LoginPage />) },
      // Telegram Mini App：由 initData 换会话，不经过 ProtectedLayout 的登录跳转。
      { path: "/tg", element: lazyPage(<MiniAppPage />) },
      { path: "/register", element: lazyPage(<RegisterPage />) },
      {
        path: "/",
        element: <ProtectedLayout />,
        children: [
          { index: true, element: lazyPage(<MailPage />) },
          { path: "mail", element: <RedirectToRoot /> },
          { path: "mail/starred", element: <RedirectToRoot /> },
          { path: "profile", element: lazyPage(<ProfilePage />) },
          { path: "admin", element: <AdminOnly>{lazyPage(<AdminPage />)}</AdminOnly> },
        ],
      },
      { path: "*", element: lazyPage(<NotFoundPage />) },
    ],
  },
])

ReactDOM.createRoot(document.getElementById("root")!).render(
  <React.StrictMode>
    <RootErrorBoundary>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
        <SiteTitleSync />
        <Toaster />
        <LanguageDomSync />
        <InputModalitySync />
      </QueryClientProvider>
    </RootErrorBoundary>
  </React.StrictMode>
)
