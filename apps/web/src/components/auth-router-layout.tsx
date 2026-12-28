import * as React from "react"
import { Outlet, useMatch } from "react-router-dom"
import { AdminOnly } from "@/components/admin-only"
import { CommandPalette } from "@/components/command-palette"
import { AuthGuard } from "@/components/auth-guard"

// Keep authentication-only dependencies out of the public entry chunk. The
// layout is loaded only when the router enters the authenticated branch.
export function AuthenticatedLayout() {
  const mail = useMatch("/")
  return (
    <AuthGuard>
      {!mail && <CommandPalette />}
      <Outlet />
    </AuthGuard>
  )
}

export function AdminRoute({ children }: { children: React.ReactNode }) {
  return <AdminOnly>{children}</AdminOnly>
}
