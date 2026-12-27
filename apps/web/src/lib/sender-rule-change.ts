import type { AllowedSender, BlockedSender } from "./api"

type Rule = AllowedSender | BlockedSender
export type SenderRuleInput = Pick<Rule, "mailboxId" | "email" | "reason">

// 两个表单共享索引，输入地址和备注时不再逐项扫描两份名单。
export function indexSenderRules(rules: readonly Rule[]) {
  const byScope = new Map<string, Map<string, Rule>>()
  for (const rule of rules) {
    let addresses = byScope.get(rule.mailboxId)
    if (!addresses) {
      addresses = new Map()
      byScope.set(rule.mailboxId, addresses)
    }
    addresses.set(rule.email.toLowerCase(), rule)
  }
  return byScope
}

export type SenderRuleIndex = ReturnType<typeof indexSenderRules>

export function planSenderRule(
  input: SenderRuleInput,
  rules: SenderRuleIndex,
  oppositeRules: SenderRuleIndex,
  uncertain: boolean
) {
  const email = input.email.trim().toLowerCase()
  const existing = rules.get(input.mailboxId)?.get(email)
  const opposite = oppositeRules.get(input.mailboxId)?.get(email)
  // dropOppositeSenderRule 同时删除账号级和当前邮箱的反向规则。
  const globalOpposite = input.mailboxId ? oppositeRules.get("")?.get(email) : undefined
  const unchanged =
    !uncertain &&
    !opposite &&
    !globalOpposite &&
    !!existing &&
    existing.reason === input.reason.trim()
  return {
    input,
    existing,
    opposite,
    globalOpposite,
    uncertain,
    unchanged,
    needsConfirmation: !unchanged && (uncertain || !!existing || !!opposite || !!globalOpposite),
  }
}

export type SenderRulePlan = ReturnType<typeof planSenderRule>

// 刷新可能替换对象。只有用户核对过的内容和目标仍一致，确认才能继续。
export function sameSenderRulePlan(a: SenderRulePlan, b: SenderRulePlan) {
  return (
    a.input.mailboxId === b.input.mailboxId &&
    a.input.email === b.input.email &&
    a.input.reason === b.input.reason &&
    a.uncertain === b.uncertain &&
    a.existing?.id === b.existing?.id &&
    a.existing?.reason === b.existing?.reason &&
    a.opposite?.id === b.opposite?.id &&
    a.opposite?.reason === b.opposite?.reason &&
    a.globalOpposite?.id === b.globalOpposite?.id &&
    a.globalOpposite?.reason === b.globalOpposite?.reason
  )
}

// 同地址、同范围的 upsert 会沿用原 ID 和创建时间，删除确认也必须核对原因。
export function hasReviewedSenderRule(reviewed: Rule, rules: readonly Rule[]) {
  return rules.some(
    (rule) =>
      rule.id === reviewed.id &&
      rule.mailboxId === reviewed.mailboxId &&
      rule.email === reviewed.email &&
      rule.reason === reviewed.reason &&
      rule.createdAt === reviewed.createdAt
  )
}
