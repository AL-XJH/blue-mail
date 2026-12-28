import * as React from "react"
import { Outlet } from "react-router-dom"
import { AdminOnly } from "@/components/admin-only"
import { AuthGuard } from "@/components/auth-guard"

// Keep authentication-only dependencies out of the public entry chunk. The
// layout is loaded only when the router enters the authenticated branch.
export function AuthenticatedLayout() {
  return (
    <AuthGuard>
      <Outlet />
    </AuthGuard>
  )
}

export function AdminRoute({ children }: { children: React.ReactNode }) {
  return <AdminOnly>{children}</AdminOnly>
}
