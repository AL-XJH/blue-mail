import assert from "node:assert/strict"
import { test } from "node:test"
import { extractVerificationCode } from "../src/lib/verification-code.ts"

// The message row runs the snippet fallback even when the API found no verification code.
test("business codes do not trigger inline or standalone verification badges", () => {
  for (const label of ["ZIP code", "postal code", "error code", "QR code", "promo code", "クーポンコード"]) {
    for (const separator of [": ", "\n"]) {
      const text = label + separator + "123456"
      assert.equal(extractVerificationCode("", text), "", text)
    }
  }
  assert.equal(extractVerificationCode("", "Error code 5001. Your login code is 876543"), "876543")
})

test("email address fragments cannot displace a real code in the subject", () => {
  for (const address of ["user@abc12.example.com", "123456@example.org", "user+654321@example.org"]) {
    const text = "Your verification code was sent to " + address
    assert.equal(extractVerificationCode("Login code: 765432", text), "765432", address)
  }
})

test("snippet fallback still recognizes real codes and skips URL parameters", () => {
  for (const [text, expected] of [
    ["Your code is 482913", "482913"],
    ["验证码=857149", "857149"],
    ["Your confirmation code is:510862The code is valid for 15 minutes.", "510862"],
    ["Grok sign-in code: 501-126", "501-126"],
    ["Please enter the code to verify your account. 264248", "264248"],
    ["Your verification code: 482913,contact user@example.org", "482913"],
    ["Visit https://example.org/?code=123456", ""],
  ]) assert.equal(extractVerificationCode("", text), expected, text)
})
