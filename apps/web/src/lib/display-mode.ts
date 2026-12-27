import { createDisplayPreference } from "./display-preference"

export type DisplayMode = "detailed" | "compact"

const mode = createDisplayPreference<DisplayMode>(
  "blue-mail:display-mode",
  "blue-mail:display-mode",
  (raw) => (raw === "compact" ? "compact" : "detailed")
)

export function useDisplayMode() {
  return [mode.useValue(), mode.set] as const
}
