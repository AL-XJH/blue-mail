import React from "react"
import ReactDOM from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import {
  Navigate,
  Outlet,
  RouterProvider,
  createBrowserRouter,
  useLocation,
  useMatch,
} from "react-router-dom"
import { getInitialLanguage, translateUiText } from "@/lib/language"
import {
  IndexedQueryCache,
  persistQueryCache,
  restoreQueryCache,
  shouldRetryQuery,
} from "@/lib/query-cache"
import { clearAccountCache, setUnauthorizedHandler } from "@/lib/auth-session"
import {
  GlobalEffectsBoundary,
  RootErrorBoundary,
  RouteErrorPage,
} from "@/components/route-error-page"
import "./index.css"

const GlobalEffects = React.lazy(() =>
  import("@/components/global-effects").then((module) => ({ default: module.GlobalEffects }))
)
const AuthenticatedLayout = React.lazy(() =>
  import("@/components/auth-router-layout").then((module) => ({
    default: module.AuthenticatedLayout,
  }))
)
const AdminRoute = React.lazy(() =>
  import("@/components/auth-router-layout").then((module) => ({ default: module.AdminRoute }))
)

const LoginPage = React.lazy(() =>
  import("@/pages/login").then((module) => ({ default: module.LoginPage }))
)
const RegisterPage = React.lazy(() =>
  import("@/pages/register").then((module) => ({ default: module.RegisterPage }))
)
const MailPage = React.lazy(() =>
  import("@/pages/mail").then((module) => ({ default: module.MailPage }))
)
const AdminPage = React.lazy(async () => {
  const [{ AdminPage }, { SidebarTooltips }] = await Promise.all([
    import("@/pages/admin"),
    import("@/components/ui/sidebar-tooltip"),
  ])
  return {
    default: () => (
      <SidebarTooltips>
        <AdminPage />
      </SidebarTooltips>
    ),
  }
})
const ProfilePage = React.lazy(() =>
  import("@/pages/profile").then((module) => ({ default: module.ProfilePage }))
)
const NotFoundPage = React.lazy(() =>
  import("@/pages/not-found").then((module) => ({ default: module.NotFoundPage }))
)
// 与页面分块并行加载同源 SDK，等到初始化后再读取 initData 和注册主题事件。
// React.lazy 复用这次加载。脚本不可用时仍由页面读取 URL 中的 tgWebAppData。
function loadTelegramSdk() {
  if (window.Telegram?.WebApp) return Promise.resolve()
  return new Promise<void>((resolve) => {
    const script = document.createElement("script")
    script.src = __TELEGRAM_SDK_URL__
    const finish = () => {
      window.clearTimeout(timer)
      script.onload = script.onerror = null
      resolve()
    }
    const timer = window.setTimeout(finish, 5000)
    script.onload = script.onerror = finish
    document.head.appendChild(script)
  })
}

const MiniAppPage = React.lazy(async () => {
  const [page] = await Promise.all([import("@/pages/miniapp"), loadTelegramSdk()])
  return { default: page.MiniAppPage }
})

function lazyPage(element: React.ReactNode) {
  return (
    <React.Suspense
      fallback={
        <div
          role="status"
          aria-live="polite"
          aria-busy="true"
          className="grid min-h-dvh place-items-center px-4 py-8"
        >
          <div className="grid w-full max-w-48 justify-items-center gap-3 rounded-xl border bg-card p-6 text-center shadow-[var(--panel-shadow)]">
            <img src="/blue-mail-logo.svg" alt="" className="size-12" />
            <span className="text-sm font-medium leading-5 text-card-foreground">
              {translateUiText("加载中…", getInitialLanguage())}
            </span>
            <span
              aria-hidden="true"
              className="route-loading-track h-1 w-full overflow-hidden rounded-full bg-stats-track"
            />
          </div>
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

function AppLayout() {
  const miniApp = useMatch("/tg")
  return (
    <>
      {!miniApp && window.top === window && <PwaStatus production={import.meta.env.PROD} />}
      <Outlet />
    </>
  )
}

const queryClient = new QueryClient({
  queryCache: new IndexedQueryCache(),
  defaultOptions: {
    queries: {
      refetchOnWindowFocus: false,
      staleTime: 10_000,
      retry: shouldRetryQuery,
    },
  },
})
// 必须在第一次渲染前 hydrate，否则还是会先闪一下骨架屏
restoreQueryCache(queryClient)
persistQueryCache(queryClient)
// Register session cleanup before any route effect can issue an API request.
// The callback module is tiny, so this keeps the API implementation deferred.
setUnauthorizedHandler(() => clearAccountCache(queryClient, "registration"))
const router = createBrowserRouter([
  {
    // 无路径的父路由挂载全局状态并兜住子路由的渲染错误：懒加载分块失效时
    // React Router 默认会显示英文错误页，用户没有任何恢复入口。
    element: <AppLayout />,
    errorElement: <RouteErrorPage />,
    children: [
      { path: "/login", element: lazyPage(<LoginPage />) },
      // Telegram Mini App：由 initData 换会话，不经过 AuthGuard 的登录跳转。
      { path: "/tg", element: lazyPage(<MiniAppPage />) },
      { path: "/register", element: lazyPage(<RegisterPage />) },
      {
        path: "/",
        element: lazyPage(<AuthenticatedLayout />),
        children: [
          { index: true, element: lazyPage(<MailPage />) },
          { path: "mail", element: <RedirectToRoot /> },
          { path: "mail/starred", element: <RedirectToRoot /> },
          { path: "profile", element: lazyPage(<ProfilePage />) },
          {
            path: "admin",
            element: lazyPage(<AdminRoute>{lazyPage(<AdminPage />)}</AdminRoute>),
          },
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
        <GlobalEffectsBoundary>
          <React.Suspense fallback={null}>
            <GlobalEffects router={router} />
          </React.Suspense>
        </GlobalEffectsBoundary>
      </QueryClientProvider>
    </RootErrorBoundary>
  </React.StrictMode>
)
