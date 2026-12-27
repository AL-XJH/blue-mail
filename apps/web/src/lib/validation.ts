export function validatePasswordConfirm(
  password: string,
  confirmPassword: string,
  message?: string
): void {
  if (password !== confirmPassword) {
    throw new Error(message || "两次输入的密码不一致")
  }
}

// 仅用于新账号密码。登录、备份密码和第三方凭据有各自的规则。
export function newPasswordProblem(password: string) {
  if (password.length > 72 || new TextEncoder().encode(password).length > 72)
    return "密码过长，最多 72 字节（一个中文字符约占 3 字节）"
  if (password.length < 10) return "密码至少需要 10 个字符"
  if (/^[0-9]+$/.test(password)) return "密码不能全部是数字"
  if (!/\p{L}/u.test(password) || !/[0-9]/.test(password))
    return "密码至少需要包含 1 个字母和 1 个数字"
  return ""
}

// 配额 0 表示不限，禁止空串、小数和指数记法被隐式转换成零。
export function parsePermissionQuota(raw: string): number | null {
  if (!/^\d+$/.test(raw)) return null
  const value = Number(raw)
  return Number.isSafeInteger(value) ? value : null
}
