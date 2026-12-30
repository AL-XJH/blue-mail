import { PUBLIC_SETTINGS_PATH, request, requireSavedItem } from "./api-request"
import { ApiError } from "./ui-errors"
import type {
  User,
  UserPreferences,
  PublicSettings,
  LoginPayload,
  LoginResponse,
  RegisterPayload,
  LinuxDoPendingRegistration,
  LinuxDoRegistrationPayload,
} from "./api-types"

// 只有密码登录的第一步可以返回挑战。其余成功响应都必须明确对应一个可用账号，
// 避免清掉当前会话后才发现返回的是空对象或另一次挑战。
function authenticatedUser(data: LoginResponse) {
  const user = data?.user
  if (
    !user ||
    user.disabled ||
    (data.twoFactorRequired !== undefined && data.twoFactorRequired !== false) ||
    data.challengeToken !== undefined
  )
    throw new ApiError(0, "响应内容格式错误")
  return { user: requireSavedItem(user) }
}

async function submitAuth(
  path: string,
  payload: RegisterPayload | LinuxDoRegistrationPayload | { code: string }
) {
  return authenticatedUser(
    await request<LoginResponse>(path, { method: "POST", body: JSON.stringify(payload) })
  )
}

export const authApi = {
  publicSettings: () => request<PublicSettings>(PUBLIC_SETTINGS_PATH),
  register: (payload: RegisterPayload) => submitAuth("/api/auth/register", payload),
  login: async (payload: LoginPayload): Promise<LoginResponse> => {
    const data = await request<LoginResponse>("/api/auth/login", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    if (data?.twoFactorRequired !== true) return authenticatedUser(data)
    if (
      payload.challengeToken ||
      data.user !== undefined ||
      typeof data.challengeToken !== "string" ||
      !data.challengeToken.trim()
    )
      throw new ApiError(0, "响应内容格式错误")
    return { twoFactorRequired: true, challengeToken: data.challengeToken }
  },
  linuxDoPendingRegistration: () =>
    request<LinuxDoPendingRegistration>("/api/auth/linuxdo/pending-registration"),
  linuxDoRegister: (payload: LinuxDoRegistrationPayload) =>
    submitAuth("/api/auth/linuxdo/register", payload),
  linuxDoTwoFactor: (code: string) => submitAuth("/api/auth/linuxdo/2fa", { code }),
  logout: async () => {
    const result = await request<{ ok: boolean }>("/api/auth/logout", { method: "POST" })
    // 清除本地身份前必须确认服务端已处理退出，空响应不能证明 Cookie 已失效。
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  me: (signal?: AbortSignal) =>
    request<{ user: User; preferences?: UserPreferences }>("/api/me", { signal }),
}
