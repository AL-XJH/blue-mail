// Count Unicode code points, matching Go's utf8.RuneCountInString. Do not trim
// or normalize: recovery must use the exact password originally supplied.
// Keep in sync with validNewBackupPassword in
// apps/api/cmd/backup/password_file.go: 8-128 code points, at least one
// character outside \p{White_Space}/\p{Cf}, and no \p{Cc}/\p{Cs}. The Go check
// uses strings.TrimSpace and therefore accepts a password made only of \p{Cf}
// (for example U+200B); reconcile that difference before changing either side.
export function validNewBackupPassword(value: string): boolean {
  const characters = Array.from(value).length
  return (
    characters >= 8 &&
    characters <= 128 &&
    !/^[\p{White_Space}\p{Cf}]*$/u.test(value) &&
    !/[\p{Cc}\p{Cs}]/u.test(value)
  )
}
