import { createDisplayPreference } from "./display-preference"

const avatars = createDisplayPreference(
  "blue-mail.show-sender-avatars",
  "blue-mail:sender-avatars-change",
  (raw) => raw !== "false"
)

export const setShowSenderAvatars = avatars.set

export function useShowSenderAvatars(): [boolean, (value: boolean) => void] {
  return [avatars.useValue(), setShowSenderAvatars]
}
