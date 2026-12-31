import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Slot } from "@radix-ui/react-slot"
import { cva, type VariantProps } from "class-variance-authority"
import { PanelLeftOpen } from "lucide-react"

import { useIsMobile } from "@/hooks/use-mobile"
import { cn, isComposing } from "@/lib/utils"
import { DesktopSidebar } from "@/components/desktop-sidebar"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import type { SidebarTooltipProps } from "@/components/ui/sidebar-tooltip"

const SIDEBAR_COOKIE_NAME = "sidebar_state"
const SIDEBAR_COOKIE_MAX_AGE = 60 * 60 * 24 * 7
const SIDEBAR_WIDTH = "16rem"
const SIDEBAR_WIDTH_ICON = "3rem"
const SIDEBAR_KEYBOARD_SHORTCUT = "b"

function getSidebarCookieOpen(): boolean | undefined {
  if (typeof document === "undefined") return undefined
  const prefix = `${SIDEBAR_COOKIE_NAME}=`
  let cookie
  try {
    cookie = document.cookie.split(/;\s*/).find((item) => item.startsWith(prefix))
  } catch {
    // 浏览器禁用 Cookie 时，侧栏仍可按默认状态打开。
    return undefined
  }
  if (!cookie) return undefined
  const value = cookie.slice(prefix.length)
  if (value === "true") return true
  if (value === "false") return false
  return undefined
}

type SidebarContextProps = {
  state: "expanded" | "collapsed"
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
  openMobile: boolean
  setOpenMobile: (open: boolean) => void
  isMobile: boolean
  toggleSidebar: () => void
  registerCollapsible: () => () => void
}

const SidebarContext = React.createContext<SidebarContextProps | null>(null)

function useSidebar() {
  const context = React.useContext(SidebarContext)
  if (!context) {
    throw new Error("useSidebar must be used within a SidebarProvider.")
  }

  return context
}

const SidebarProvider = React.forwardRef<
  HTMLDivElement,
  React.ComponentProps<"div"> & {
    defaultOpen?: boolean
    open?: boolean
    onOpenChange?: (open: boolean) => void
    // 由独立面板或抽屉控制布局时，将快捷键交给实际的开关。
    onShortcutToggle?: () => void
  }
>(
  (
    {
      defaultOpen,
      open: openProp,
      onOpenChange: setOpenProp,
      onShortcutToggle,
      className,
      style,
      children,
      ...props
    },
    ref
  ) => {
    const isMobile = useIsMobile()
    const [openMobile, setOpenMobile] = React.useState(false)

    // This is the internal state of the sidebar.
    // We use openProp and setOpenProp for control from outside the component.
    const [_open, _setOpen] = React.useState(() => defaultOpen ?? getSidebarCookieOpen() ?? true)
    const open = openProp ?? _open
    // onOpenChange 也可以仅用于观察。非受控时同一批次的函数式更新要依次生效。
    const pendingOpen = React.useRef(_open)
    const setOpen = React.useCallback(
      (value: React.SetStateAction<boolean>) => {
        const current = openProp ?? pendingOpen.current
        const next = typeof value === "function" ? value(current) : value
        if (openProp === undefined) {
          pendingOpen.current = next
          _setOpen(next)
        }
        setOpenProp?.(next)
      },
      [setOpenProp, openProp]
    )

    // 仅记录实际生效的变化，受控父组件可能拒绝切换。
    const previousOpen = React.useRef(open)
    React.useEffect(() => {
      if (previousOpen.current === open) return
      previousOpen.current = open
      const secure = window.location.protocol === "https:" ? "; Secure" : ""
      try {
        document.cookie = `${SIDEBAR_COOKIE_NAME}=${open}; path=/; max-age=${SIDEBAR_COOKIE_MAX_AGE}; SameSite=Lax${secure}`
      } catch {
        // 偏好写入失败不影响当前切换。
      }
    }, [open])

    // Helper to toggle the sidebar.
    const toggleSidebar = React.useCallback(() => {
      return isMobile ? setOpenMobile((open) => !open) : setOpen((open) => !open)
    }, [isMobile, setOpen, setOpenMobile])

    // 邮件页用独立面板控制宽度。没有可折叠侧栏或明确的快捷键回调时，
    // 不拦截按键，也不要把无效的切换写入后台共用的 Cookie。
    const collapsibleCount = React.useRef(0)
    const registerCollapsible = React.useCallback(() => {
      collapsibleCount.current++
      return () => {
        collapsibleCount.current--
      }
    }, [])
    React.useEffect(() => {
      const handleKeyDown = (event: KeyboardEvent) => {
        if (!onShortcutToggle && !collapsibleCount.current) return
        const target = event.target
        if (
          !event.defaultPrevented &&
          (event.metaKey || event.ctrlKey) &&
          !event.shiftKey &&
          !event.altKey &&
          !isComposing(event) &&
          event.key.toLowerCase() === SIDEBAR_KEYBOARD_SHORTCUT
        ) {
          if (target instanceof Element) {
            if (target.closest("input, textarea, select, [role=textbox]")) return
            if (target instanceof HTMLElement && target.isContentEditable) return
            // 移动侧栏本身也是 Dialog，只允许它自己的快捷键，不穿透上层对话框。
            const dialog = target.closest('dialog, [role="dialog"], [role="alertdialog"]')
            if (dialog && !dialog.matches('[data-sidebar="sidebar"][data-mobile="true"]')) return
          }
          event.preventDefault()
          if (!event.repeat) (onShortcutToggle ?? toggleSidebar)()
        }
      }

      window.addEventListener("keydown", handleKeyDown)
      return () => window.removeEventListener("keydown", handleKeyDown)
    }, [onShortcutToggle, toggleSidebar])

    // Close the mobile drawer when switching to desktop so it does not reappear later.
    React.useEffect(() => {
      if (!isMobile) setOpenMobile(false)
    }, [isMobile])

    // We add a state so that we can do data-state="expanded" or "collapsed".
    // This makes it easier to style the sidebar with Tailwind classes.
    const state = open ? "expanded" : "collapsed"

    const contextValue = React.useMemo<SidebarContextProps>(
      () => ({
        state,
        open,
        setOpen,
        isMobile,
        openMobile,
        setOpenMobile,
        toggleSidebar,
        registerCollapsible,
      }),
      [
        state,
        open,
        setOpen,
        isMobile,
        openMobile,
        setOpenMobile,
        toggleSidebar,
        registerCollapsible,
      ]
    )

    return (
      <SidebarContext.Provider value={contextValue}>
        <div
          style={
            {
              "--sidebar-width": SIDEBAR_WIDTH,
              "--sidebar-width-icon": SIDEBAR_WIDTH_ICON,
              ...style,
            } as React.CSSProperties
          }
          className={cn(
            "group/sidebar-wrapper flex min-h-svh w-full has-[[data-variant=inset]]:bg-sidebar",
            className
          )}
          ref={ref}
          {...props}
        >
          {children}
        </div>
      </SidebarContext.Provider>
    )
  }
)
SidebarProvider.displayName = "SidebarProvider"

const SidebarSheetContent = React.forwardRef<
  React.ElementRef<typeof SheetContent>,
  React.ComponentProps<typeof SheetContent>
>(({ className, side = "left", ...props }, ref) => (
  <SheetContent
    {...props}
    ref={ref}
    side={side}
    data-sidebar="sidebar"
    data-mobile="true"
    className={cn(
      "w-[86vw] max-w-80 bg-sidebar p-0 text-sidebar-foreground [&>button]:hidden",
      className
    )}
    aria-describedby={undefined}
  />
))
SidebarSheetContent.displayName = "SidebarSheetContent"

const Sidebar = React.forwardRef<
  HTMLDivElement,
  React.ComponentProps<"div"> & {
    side?: "left" | "right"
    variant?: "sidebar" | "floating" | "inset"
    collapsible?: "offcanvas" | "icon" | "none"
    collapsed?: boolean
  }
>(
  (
    {
      side = "left",
      variant = "sidebar",
      collapsible = "offcanvas",
      collapsed = false,
      className,
      children,
      ...props
    },
    ref
  ) => {
    const { isMobile, state, openMobile, setOpenMobile, registerCollapsible, setOpen } =
      useSidebar()
    React.useLayoutEffect(() => {
      if (collapsible !== "none") return registerCollapsible()
    }, [collapsible, registerCollapsible])

    if (collapsible === "none") {
      return (
        <div
          data-sidebar="sidebar"
          data-state={collapsed ? "collapsed" : "expanded"}
          data-collapsible={collapsed ? "icon" : ""}
          className={cn(
            "group flex h-full w-[var(--sidebar-width)] flex-col bg-sidebar text-sidebar-foreground",
            className
          )}
          ref={ref}
          {...props}
        >
          {children}
        </div>
      )
    }

    if (isMobile) {
      return (
        <Sheet open={openMobile} onOpenChange={setOpenMobile}>
          <SidebarSheetContent ref={ref} {...props} className={className} side={side}>
            <SheetHeader className="sr-only">
              <SheetTitle>{uiText("导航")}</SheetTitle>
            </SheetHeader>
            <div className="flex h-full w-full flex-col">{children}</div>
          </SidebarSheetContent>
        </Sheet>
      )
    }

    if (collapsible === "icon" && side === "left" && variant === "sidebar") {
      return (
        <DesktopSidebar
          collapsed={state === "collapsed"}
          onCollapseChange={(fold) => setOpen(!fold)}
        >
          <div
            ref={ref}
            data-state={state}
            data-collapsible={state === "collapsed" ? "icon" : ""}
            data-side={side}
            data-variant={variant}
            data-sidebar="sidebar"
            className={cn(
              "group flex h-full flex-col bg-sidebar text-sidebar-foreground",
              className
            )}
            {...props}
          >
            {children}
          </div>
        </DesktopSidebar>
      )
    }

    return (
      <div
        ref={ref}
        className="group peer hidden text-sidebar-foreground md:block"
        data-state={state}
        data-collapsible={state === "collapsed" ? collapsible : ""}
        data-variant={variant}
        data-side={side}
      >
        {/* This is what handles the sidebar gap on desktop */}
        <div
          className={cn(
            "relative w-[var(--sidebar-width)] bg-transparent transition-[width]",
            "group-data-[collapsible=offcanvas]:w-0",
            "group-data-[side=right]:rotate-180",
            variant === "floating" || variant === "inset"
              ? "group-data-[collapsible=icon]:w-[calc(var(--sidebar-width-icon)+1rem)]"
              : "group-data-[collapsible=icon]:w-[var(--sidebar-width-icon)]"
          )}
        />
        <div
          className={cn(
            "fixed inset-y-0 z-10 hidden h-svh w-[var(--sidebar-width)] transition-[left,right,width] md:flex",
            side === "left"
              ? "left-0 group-data-[collapsible=offcanvas]:left-[calc(var(--sidebar-width)*-1)]"
              : "right-0 group-data-[collapsible=offcanvas]:right-[calc(var(--sidebar-width)*-1)]",
            // Adjust the padding for floating and inset variants.
            variant === "floating" || variant === "inset"
              ? "p-2 group-data-[collapsible=icon]:w-[calc(var(--sidebar-width-icon)+1rem+2px)]"
              : "group-data-[collapsible=icon]:w-[var(--sidebar-width-icon)] group-data-[side=left]:border-r group-data-[side=right]:border-l",
            className
          )}
          {...props}
        >
          <div
            data-sidebar="sidebar"
            className="flex h-full w-full flex-col bg-sidebar group-data-[variant=floating]:rounded-lg group-data-[variant=floating]:border group-data-[variant=floating]:border-sidebar-border group-data-[variant=floating]:shadow"
          >
            {children}
          </div>
        </div>
      </div>
    )
  }
)
Sidebar.displayName = "Sidebar"

const SidebarTrigger = React.forwardRef<
  React.ElementRef<typeof Button>,
  React.ComponentProps<typeof Button>
>(({ className, onClick, ...props }, ref) => {
  useUiLanguage()
  const { toggleSidebar } = useSidebar()

  return (
    <Button
      ref={ref}
      type="button"
      data-sidebar="trigger"
      variant="ghost"
      size="icon"
      className={className}
      onClick={(event) => {
        onClick?.(event)
        if (!event.defaultPrevented) toggleSidebar()
      }}
      {...props}
    >
      <PanelLeftOpen />
      <span className="sr-only">{uiText("切换侧栏")}</span>
    </Button>
  )
})
SidebarTrigger.displayName = "SidebarTrigger"

const SidebarRail = React.forwardRef<HTMLButtonElement, React.ComponentProps<"button">>(
  ({ className, ...props }, ref) => {
    useUiLanguage()
    const { toggleSidebar } = useSidebar()

    return (
      <Button
        variant="ghost"
        ref={ref}
        type="button"
        data-sidebar="rail"
        aria-label={uiText("切换侧栏")}
        tabIndex={-1}
        onClick={toggleSidebar}
        title={uiText("切换侧栏")}
        className={cn(
          "absolute inset-y-0 z-20 hidden h-full w-4 -translate-x-1/2 border-0 p-0 hover:bg-transparent active:bg-transparent after:absolute after:inset-y-0 after:left-1/2 after:w-[2px] hover:after:bg-sidebar-border group-data-[side=left]:-right-4 group-data-[side=right]:left-0 sm:flex",
          "[[data-side=left]_&]:cursor-w-resize [[data-side=right]_&]:cursor-e-resize",
          "[[data-side=left][data-state=collapsed]_&]:cursor-e-resize [[data-side=right][data-state=collapsed]_&]:cursor-w-resize",
          "group-data-[collapsible=offcanvas]:translate-x-0 group-data-[collapsible=offcanvas]:after:left-full group-data-[collapsible=offcanvas]:hover:bg-sidebar",
          "[[data-side=left][data-collapsible=offcanvas]_&]:-right-2",
          "[[data-side=right][data-collapsible=offcanvas]_&]:-left-2",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarRail.displayName = "SidebarRail"

const SidebarInset = React.forwardRef<HTMLDivElement, React.ComponentProps<"main">>(
  ({ className, ...props }, ref) => {
    return (
      <main
        ref={ref}
        className={cn(
          "relative flex min-w-0 w-full flex-1 flex-col bg-background",
          "md:peer-data-[variant=inset]:m-2 md:peer-data-[state=collapsed]:peer-data-[variant=inset]:ml-2 md:peer-data-[variant=inset]:ml-0 md:peer-data-[variant=inset]:rounded-xl md:peer-data-[variant=inset]:shadow",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarInset.displayName = "SidebarInset"

const SidebarHeader = React.forwardRef<HTMLDivElement, React.ComponentProps<"div">>(
  ({ className, ...props }, ref) => {
    return (
      <div
        ref={ref}
        data-sidebar="header"
        className={cn(
          "flex min-h-14 shrink-0 flex-col justify-center gap-2 border-b border-border/70 px-3 py-2 group-data-[collapsible=icon]:px-2 md:min-h-16",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarHeader.displayName = "SidebarHeader"

const SidebarFooter = React.forwardRef<HTMLDivElement, React.ComponentProps<"div">>(
  ({ className, ...props }, ref) => {
    return (
      <div
        ref={ref}
        data-sidebar="footer"
        className={cn(
          "flex shrink-0 flex-col gap-1 border-t border-border/70 px-1 pt-2 pb-[max(0.5rem,env(safe-area-inset-bottom))]",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarFooter.displayName = "SidebarFooter"

const SidebarContent = React.forwardRef<HTMLDivElement, React.ComponentProps<"div">>(
  ({ className, ...props }, ref) => {
    return (
      <div
        ref={ref}
        data-sidebar="content"
        className={cn(
          "flex min-h-0 flex-1 flex-col overflow-x-hidden overflow-y-auto px-1 py-2 [scrollbar-gutter:stable] group-data-[collapsible=icon]:gap-1 group-data-[collapsible=icon]:px-0 group-data-[collapsible=icon]:[scrollbar-gutter:stable_both-edges]",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarContent.displayName = "SidebarContent"

const SidebarGroup = React.forwardRef<HTMLDivElement, React.ComponentProps<"div">>(
  ({ className, ...props }, ref) => {
    return (
      <div
        ref={ref}
        data-sidebar="group"
        className={cn(
          "relative flex w-full min-w-0 shrink-0 flex-col group-data-[collapsible=icon]:not-has-[li,.skeleton-shimmer]:hidden",
          className
        )}
        {...props}
      />
    )
  }
)
SidebarGroup.displayName = "SidebarGroup"

function SidebarGroupHeading({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div className={cn("flex items-center justify-between px-2 pb-1 pt-1", className)} {...props} />
  )
}

const SidebarGroupLabel = React.forwardRef<
  HTMLDivElement,
  React.ComponentProps<"div"> & { asChild?: boolean }
>(({ className, asChild = false, ...props }, ref) => {
  const Comp = asChild ? Slot : "div"

  return (
    <Comp
      ref={ref}
      data-sidebar="group-label"
      className={cn(
        "flex h-5 shrink-0 items-center text-xs font-semibold uppercase text-muted-foreground",
        className
      )}
      {...props}
    />
  )
})
SidebarGroupLabel.displayName = "SidebarGroupLabel"

const SidebarGroupContent = React.forwardRef<HTMLDivElement, React.ComponentProps<"div">>(
  ({ className, ...props }, ref) => (
    <div
      ref={ref}
      data-sidebar="group-content"
      className={cn("w-full text-sm", className)}
      {...props}
    />
  )
)
SidebarGroupContent.displayName = "SidebarGroupContent"

const SidebarMenu = React.forwardRef<HTMLUListElement, React.ComponentProps<"ul">>(
  ({ className, ...props }, ref) => (
    <ul
      ref={ref}
      data-sidebar="menu"
      className={cn("flex w-full min-w-0 flex-col gap-1", className)}
      {...props}
    />
  )
)
SidebarMenu.displayName = "SidebarMenu"

const SidebarMenuItem = React.forwardRef<HTMLLIElement, React.ComponentProps<"li">>(
  ({ className, ...props }, ref) => (
    <li
      ref={ref}
      data-sidebar="menu-item"
      className={cn("group/menu-item relative", className)}
      {...props}
    />
  )
)
SidebarMenuItem.displayName = "SidebarMenuItem"

const sidebarMenuButtonVariants = cva(
  "peer/menu-button flex w-full items-center gap-2 overflow-hidden rounded-lg px-2 text-left text-sm outline-none ring-sidebar-ring transition-[width,height,padding,color,background-color,box-shadow] hover:bg-sidebar-accent/80 hover:text-sidebar-accent-foreground focus-visible:ring-inset focus-visible:ring-2 active:bg-sidebar-accent active:text-sidebar-accent-foreground disabled:pointer-events-none disabled:opacity-50 aria-disabled:pointer-events-none aria-disabled:opacity-50 data-[active=true]:bg-brand-soft data-[active=true]:font-medium data-[active=true]:text-brand-strong data-[active=true]:shadow-[inset_0_0_0_1px_hsl(var(--brand)/0.08)] data-[state=open]:hover:bg-sidebar-accent data-[state=open]:hover:text-sidebar-accent-foreground group-data-[collapsible=icon]:mx-auto group-data-[collapsible=icon]:h-9 group-data-[collapsible=icon]:max-w-9 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0 [&>span:last-child]:truncate [&>svg]:size-4 [&>svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "hover:bg-sidebar-accent hover:text-sidebar-accent-foreground",
        outline:
          "bg-background shadow-[0_0_0_1px_hsl(var(--sidebar-border))] hover:bg-sidebar-accent hover:text-sidebar-accent-foreground hover:shadow-[0_0_0_1px_hsl(var(--sidebar-accent))]",
      },
      size: {
        default: "h-9 text-sm",
        sm: "h-7 text-xs",
        lg: "h-12 text-sm",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

// 邮件和个人设置侧栏没有提示框，不加载定位库，也不让每个文件夹订阅折叠状态。
const MenuTooltip = React.createContext<React.ComponentType<SidebarTooltipProps>>(
  React.lazy(() => import("@/components/ui/sidebar-tooltip"))
)
const SidebarTooltipProvider = MenuTooltip.Provider

function MenuButtonTooltip(props: Omit<SidebarTooltipProps, "hidden">) {
  const Tooltip = React.useContext(MenuTooltip)
  const { isMobile, state } = useSidebar()
  return <Tooltip {...props} hidden={state !== "collapsed" || isMobile} />
}

const SidebarMenuButton = React.forwardRef<
  HTMLButtonElement,
  React.ComponentProps<"button"> & {
    asChild?: boolean
    isActive?: boolean
    tooltip?: SidebarTooltipProps["tooltip"]
  } & VariantProps<typeof sidebarMenuButtonVariants>
>(
  (
    {
      asChild = false,
      isActive = false,
      variant = "default",
      size = "default",
      tooltip,
      className,
      ...props
    },
    ref
  ) => {
    const Comp = asChild ? Slot : "button"
    const button = (
      <Comp
        ref={ref}
        data-sidebar="menu-button"
        data-size={size}
        data-active={isActive}
        className={cn(sidebarMenuButtonVariants({ variant, size }), className)}
        {...props}
      />
    )

    return tooltip ? <MenuButtonTooltip tooltip={tooltip}>{button}</MenuButtonTooltip> : button
  }
)
SidebarMenuButton.displayName = "SidebarMenuButton"

export {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupHeading,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarSheetContent,
  SidebarTooltipProvider,
  SidebarTrigger,
  useSidebar,
}
