import * as React from "react"
import { RotateCcw } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { uiText } from "@/lib/language"

// 在弹窗内重建失败的 lazy 实例，重试时保留弹窗外的表单和列表。
export function createDialogModule<Props extends object>(
  load: () => Promise<{ default: React.ComponentType<Props> }>,
  title: string
) {
  const InitialContent = React.lazy(load)
  return class DialogModule extends React.Component<
    Props,
    { Content: React.LazyExoticComponent<React.ComponentType<Props>>; failed: boolean }
  > {
    state = { Content: InitialContent, failed: false }

    static getDerivedStateFromError() {
      return { failed: true }
    }

    render() {
      if (!this.state.failed) return React.createElement(this.state.Content, this.props)
      return (
        <DialogContent aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle>{uiText(title)}</DialogTitle>
          </DialogHeader>
          <p role="alert" className="text-sm text-destructive">
            {uiText("加载失败，请重试。")}
          </p>
          <Button
            type="button"
            variant="outline"
            className="min-w-0 max-w-full justify-self-start [&>svg]:text-icon-muted [&>svg]:transition-colors hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover"
            onClick={() => this.setState({ Content: React.lazy(load), failed: false })}
          >
            <ActionLabel icon={RotateCcw}>{uiText("重试")}</ActionLabel>
          </Button>
        </DialogContent>
      )
    }
  }
}
