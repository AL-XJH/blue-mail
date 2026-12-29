package app

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// 验证码识别。
//
// 旧实现是「含关键词的那一行里找第一个 4-8 位数字」。遇到营销邮件就完蛋：
// NVIDIA 的新闻邮件整封正文是一行 2600 字的段落，里面有 "promo code PERPLEXITYRTX"，
// 也有 "GeForce 8800 GTX"，于是 8800 被当成验证码。
//
// 现在是「关键词后面一小段窗口内」取值：真验证码永远紧跟在关键词后面
// （验证码：857149 / verification code is 638204 / passcode 5521），营销文里的数字离关键词很远。
// 和前端 apps/web/src/lib/verification-code.ts 保持一致。
// 日语里裸的「コード」太泛：クーポンコード、エラーコード、郵便コード 后面
// 的码都不是验证码；只在没有这些促销/业务前缀时才算验证码关键词。
var japanesePromoCodeSuffix = regexp.MustCompile(`(?:クーポン|プロモ(?:ーション)?|割引|紹介|招待|キャンペーン|ポイント|ギフト|特典|商品|シリアル|郵便|エラー|二次元)\s*コード\s*[:：]?\s*$`)

var (
	verificationKeywordPattern = regexp.MustCompile(`(?i)(验证码|校验码|动态码|安全码|确认码|驗證碼|校驗碼|動態碼|安全碼|確認碼|一次性密碼|登入碼|绑定确认|输入以下数字|填写以下数字|输入此数字|一次性(?:代码|密码|验证码|口令)|临时(?:代码|密码|验证码|口令)|登录(?:代码|密码|码)|认证代码|verification\s*code|verify\s*code|confirmation\s*code|single[\s-]?use\s*code|security\s*code|login\s*code|sign[\s-]?in\s*code|authentication\s*code|passcode|認証コード|確認コード|セキュリティコード|ログインコード|サインインコード|ワンタイム(?:パスワード|コード)|一時(?:パスワード|コード|認証コード|確認コード|ログインコード)|コード|one[\s-]?time\s*(?:code|password)|\byour\s+code\s+is\b|\botp\b)`)
	// 有些服务把说明写成一句话，验证码放在句末：
	// "Please enter the code to verify your account. 264248"
	// 通用窗口只有 24 字，够不到句末数字；只在明确的
	// enter ... code ... verify/account 结构里放宽窗口，避免营销邮件误判。
	verificationInstructionPattern = regexp.MustCompile(`(?i)\b(?:enter|input|type|use|submit)\b[^\n]{0,40}?\bcode\b[^\n]{0,80}?\b(?:verify|verification|confirm|account|login|sign[\s-]?in)\b[^\n]{0,40}?\b(\d{3,4}\s*[-–—]\s*\d{3,4}|\d{4,8})(?:[A-Za-z]|\b)`)
	// 验证码在关键词前面：「128419 is your Altare confirmation code」。
	// 只认英文「<码> … confirmation/verification … code」结构，避免把订单号当验证码。
	verificationCodeFirstPattern = regexp.MustCompile(`(?i)\b(\d{3,4}\s*[-–—]\s*\d{3,4}|\d{4,8})\b[^\n]{0,48}?\b(?:confirmation|verification|security|login|sign[\s-]?in|authentication|access|one[\s-]?time|validation)\s+code\b`)
	verificationNumericPattern   = regexp.MustCompile(`\b(\d{4,8})(?:[A-Za-z]|\b)`)
	// "Grok sign-in code: 501-126" 这类按 3~4 位分组的连字符验证码。
	verificationGroupedPattern      = regexp.MustCompile(`\b(\d{3,4}\s*[-–—]\s*\d{3,4})(?:[A-Za-z]|\b)`)
	verificationGroupedMixedPattern = regexp.MustCompile(`\b([A-Za-z0-9]{3,4}[-–—][A-Za-z0-9]{3,4})\b`)
	verificationDashSpacePattern    = regexp.MustCompile(`\s*[-–—]\s*`)
	verificationMixedPattern        = regexp.MustCompile(`\b([0-9A-Za-z]{5,8})\b`)
	// 独立成行的验证码：Spaceship 这类模板把码单独放一行、与「临时验证码」那句
	// 隔了上百字符，24 字窗口够不到（实测 e24df7）。
	verificationStandalonePattern = regexp.MustCompile(`^(?:[0-9A-Za-z]{4,8}|[0-9A-Za-z]{3,4}[-–—][0-9A-Za-z]{3,4})$`)
)

// verificationStandaloneLines 关键词之后最多再看这么多行：模板通常会在关键词
// 说明句与验证码之间夹几行空行或链接，8 行足够覆盖，又不至于把后面的营销文扫进来。
const verificationStandaloneLines = 8

const (
	// verificationScanLimit 只看正文前若干字符：验证码永远在开头几段，
	// 全文扫描对几万字的长邮件是纯浪费。
	verificationScanLimit = 8000
	// verificationWindow 关键词之后最多看这么多个字符。
	verificationWindow = 24
)

// 邮箱本地部分也可能从数字开始，例如 123456+tag@example.org。
// 只检查当前地址，后面另附的联系邮箱不能使真实验证码失效。
var verificationMailboxSuffix = regexp.MustCompile(`(?i)^[a-z0-9._%+-]+@`)
var verificationBusinessPrefix = regexp.MustCompile(`(?i)\b(?:promo(?:tional|tion)?|coupon|discount|zip|postal|error|qr)\s+code\s*[:：]?\s*$`)

func verificationInMailbox(line string, index int) bool {
	return verificationMailboxSuffix.MatchString(line[index:min(len(line), index+320)])
}

// 默认排除紧挨 URL 和标识符分隔符的候选。仅在关键词紧接等号或
// 短横线时放行，例如「验证码=857149」，链接里的关键词已在入口排除。
func skipVerificationCandidate(line string, index, keywordEnd int) bool {
	if verificationInMailbox(line, index) {
		return true
	}
	if index == 0 {
		return false
	}
	prev := line[index-1]
	if index == keywordEnd+1 && (prev == '=' || prev == '-') {
		return false
	}
	return strings.ContainsRune("/=-_.%&?@<>#'+", rune(prev))
}

func skipVerificationKeyword(line string, start int) bool {
	// 关键词可能在查询参数名或路径中间（例如 ?login-otp=...）。
	prefix := line[max(0, start-320):start]
	prefix = prefix[strings.LastIndexAny(prefix, " \t<>()\"',;，。；、！？：")+1:]
	if strings.ContainsAny(prefix, "/?&#=@") {
		return true
	}
	return verificationInMailbox(line, start)
}

// clipRunes 只取前 limit 个 rune，避免对整行后缀做正则扫描。
func clipRunes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	count := 0
	for i := range s {
		if count == limit {
			return s[:i]
		}
		count++
	}
	return s
}

func codeInWindow(line string, start int) string {
	// 匹配起点不超过窗口，最长验证码 8 位，再多留 1 个字符供 \b 判断右边界。
	rest := clipRunes(line[start:], verificationWindow+9)
	// 先匹配 3~4 位分组码（1234-5678 / 501-126），不能先被裸数字截走前半段。
	for _, loc := range verificationGroupedPattern.FindAllStringSubmatchIndex(rest, -1) {
		if utf8.RuneCountInString(rest[:loc[2]]) > verificationWindow {
			break
		}
		if !skipVerificationCandidate(line, start+loc[2], start) {
			return verificationDashSpacePattern.ReplaceAllString(rest[loc[2]:loc[3]], "-")
		}
	}
	for _, loc := range verificationNumericPattern.FindAllStringSubmatchIndex(rest, -1) {
		if utf8.RuneCountInString(rest[:loc[2]]) > verificationWindow {
			break
		}
		if !skipVerificationCandidate(line, start+loc[2], start) {
			// 4+4 分组码单独被 numeric 截到前 4 位时，回退让 grouped 处理。
			if strings.HasPrefix(rest[loc[3]:], "-") {
				continue
			}
			return rest[loc[2]:loc[3]]
		}
	}
	for _, loc := range verificationGroupedMixedPattern.FindAllStringSubmatchIndex(rest, -1) {
		if utf8.RuneCountInString(rest[:loc[2]]) > verificationWindow {
			break
		}
		code := rest[loc[2]:loc[3]]
		if strings.ContainsAny(code, "0123456789") && !skipVerificationCandidate(line, start+loc[2], start) {
			return code
		}
	}
	for _, loc := range verificationMixedPattern.FindAllStringSubmatchIndex(rest, -1) {
		if utf8.RuneCountInString(rest[:loc[2]]) > verificationWindow {
			break
		}
		code := rest[loc[2]:loc[3]]
		if strings.ContainsAny(code, "0123456789") && !skipVerificationCandidate(line, start+loc[2], start) {
			return code
		}
	}
	return ""
}

// verificationStandaloneCode 判断一行是不是「光秃秃的验证码」。
// 必须含数字（排除单词），纯数字必须 5-8 位（排除年份 2026、日期、序号）。
func verificationStandaloneCode(line string) string {
	line = strings.TrimSpace(strings.Trim(line, "*·•-—|"))
	if !verificationStandalonePattern.MatchString(line) {
		return ""
	}
	digits, letters := 0, 0
	for _, r := range line {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters++
		}
	}
	if digits == 0 {
		return ""
	}
	if letters == 0 && len(line) < 5 {
		return ""
	}
	return line
}

// 列表每行最多扫描 8000 字符。先找三组上下文规则必含的片段，普通邮件
// 无需逐行运行正则。非 ASCII 的长 s 也能匹配英文 password。
// 新增关键词时同步检查这里。独立成行的数字仍由前文的关键词决定。
func hasVerificationHint(line string) bool {
	for i, c := range line {
		switch c {
		case '码', '碼', 'ſ':
			return true
		case '确', '数', '口', 'コ', 'パ':
			suffix := line[i:]
			if strings.HasPrefix(suffix, "确认") || strings.HasPrefix(suffix, "数字") || strings.HasPrefix(suffix, "口令") || strings.HasPrefix(suffix, "コード") || strings.HasPrefix(suffix, "パスワード") {
				return true
			}
		case 'c', 'C':
			if len(line)-i >= 4 && strings.EqualFold(line[i:i+4], "code") {
				return true
			}
		case 'o', 'O':
			if len(line)-i >= 3 && strings.EqualFold(line[i:i+3], "otp") {
				return true
			}
		case 'p', 'P':
			if len(line)-i >= 8 && strings.EqualFold(line[i:i+8], "password") {
				return true
			}
		}
	}
	return false
}

// 邮件表格会在每个单元格之间插入空格。只合并完整的六位等宽分组，
// 不能从电话号码或更长的编号里截出两组。先保留整行上下文，再走邮箱、
// URL 和促销词排除规则。每行独立处理，不跨段拼接数字。
var verificationDigitGroups = regexp.MustCompile(`\b[0-9]+(?:[\p{Zs}\t]+[0-9]+)+\b`)

const fullWidthDigitPrefix = "\xef\xbc" // 全角数字 U+FF10 到 U+FF19 的 UTF-8 前缀

// 全角逗号、冒号等也有同样的前两个字节。只在确有数字时才做转换。
func hasFullWidthDigit(s string) bool {
	for {
		_, rest, found := strings.Cut(s, fullWidthDigitPrefix)
		if !found || rest == "" {
			return false
		}
		if rest[0] >= 0x90 && rest[0] <= 0x99 {
			return true
		}
		s = rest
	}
}

func normalizeVerificationDigits(line string) string {
	if hasFullWidthDigit(line) {
		line = strings.Map(func(r rune) rune {
			if r >= '０' && r <= '９' {
				return '0' + r - '０'
			}
			return r
		}, line)
	}
	if len(line) < 7 || !verificationDigitGroups.MatchString(line) {
		return line
	}
	return verificationDigitGroups.ReplaceAllStringFunc(line, func(group string) string {
		if len(group) > 64 {
			return group
		}
		fields := strings.Fields(group)
		if len(fields) != 2 && len(fields) != 3 && len(fields) != 6 {
			return group
		}
		for _, field := range fields {
			if len(field) != 6/len(fields) {
				return group
			}
		}
		return strings.Join(fields, "")
	})
}

// 正文优先、主题兜底：主题里常出现日期、期号这类数字，
// 真正的验证码基本都在正文那句「验证码：xxxx」里。
func extractVerificationCode(subject, text string) string {
	// 先截断正文再拼主题，否则长正文会把末尾的主题（兜底来源）整体截掉。
	text = clipRunes(text, verificationScanLimit)
	const digits = "0123456789"
	for _, part := range []string{text, subject} {
		// 正文和主题各自独立。主题里的日期不能让整篇无数字的正文进入逐行匹配。
		if !strings.ContainsAny(part, digits) && !hasFullWidthDigit(part) {
			continue
		}
		// A body hint must not turn an unrelated numeric subject into a code.
		keywordLine, index := -1, -1
		for line := range strings.SplitSeq(strings.TrimSpace(part), "\n") {
			index++
			line = strings.TrimSuffix(line, "\r")
			hint := hasVerificationHint(line)
			if !hint && (keywordLine < 0 || index-keywordLine > verificationStandaloneLines) {
				continue
			}
			line = normalizeVerificationDigits(line)
			if !hint {
				if code := standaloneAfterKeyword(keywordLine, index, line); code != "" {
					return code
				}
				continue
			}
			hasDigits := strings.ContainsAny(line, digits)
			if hasDigits {
				for _, pattern := range []*regexp.Regexp{verificationInstructionPattern, verificationCodeFirstPattern} {
					for _, loc := range pattern.FindAllStringSubmatchIndex(line, -1) {
						// 说明句与前置数字都不能截取邮箱、链接或上一个业务编号。
						if skipVerificationCandidate(line, loc[2], -1) || verificationBusinessPrefix.MatchString(line[max(0, loc[2]-64):loc[2]]) {
							continue
						}
						return line[loc[2]:loc[3]]
					}
				}
			}
			for _, loc := range verificationKeywordPattern.FindAllStringIndex(line, -1) {
				if skipVerificationKeyword(line, loc[0]) {
					continue
				}
				if strings.HasSuffix(line[:loc[1]], "コード") && japanesePromoCodeSuffix.MatchString(line[:loc[1]]) {
					continue
				}
				keywordLine = index
				if hasDigits {
					if code := codeInWindow(line, loc[1]); code != "" {
						return code
					}
				}
			}
			if code := standaloneAfterKeyword(keywordLine, index, line); code != "" {
				return code
			}
		}
	}
	return ""
}

// standaloneAfterKeyword 只在关键词后的若干行内接受独立成行的验证码，
// 避免整封营销邮件里任何一个 6 位数字都被当成验证码。
func standaloneAfterKeyword(keywordLine, index int, line string) string {
	if keywordLine < 0 || index <= keywordLine || index-keywordLine > verificationStandaloneLines {
		return ""
	}
	return verificationStandaloneCode(line)
}
