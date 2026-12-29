package app

import (
	"strings"
	"testing"
)

func TestExtractVerificationCode(t *testing.T) {
	cases := []struct {
		name    string
		subject string
		text    string
		want    string
	}{
		{
			name:    "中文验证码",
			subject: "您的临时 ChatGPT 验证码",
			text:    "输入此临时验证码以继续：857149 如果并非你本人尝试创建帐户，请忽略此电子邮件。",
			want:    "857149",
		},
		{
			name:    "Microsoft 一次性代码",
			subject: "你的一次性代码",
			text: "xjh@alxjh.cn，你好!\n\n我们已收到你要求获得 Microsoft 帐户所用的一次性代码的申请。\n\n" +
				"你的一次性代码为: 725432\n\n仅在官方网站或应用上输入此代码。",
			want: "725432",
		},
		{
			name:    "英文 single-use code",
			subject: "Your single-use code",
			text:    "Your single-use code is 638204.",
			want:    "638204",
		},
		{
			name:    "英文 verification code",
			subject: "Your GitHub verification code",
			text:    "Your one-time verification code is 638204. It expires in 15 minutes.",
			want:    "638204",
		},
		{
			name:    "passcode",
			subject: "Notion login code",
			text:    "Use passcode 5521 to finish signing in. If this wasn't you, ignore this email.",
			want:    "5521",
		},
		{
			name:    "英文说明句后的验证码",
			subject: "Verification Code from Alibaba Group",
			text:    "Please enter the code to verify your account. 264248 Note: After your account is verified, you can modify your password.",
			want:    "264248",
		},
		{
			name:    "Meta 登录码不能在窗口边界截断",
			subject: "",
			text: "XJH，你好： 你可以输入以下验证码来登录你的 Meta 账户。 " +
				"登录码 362185 如果未尝试登录，你可以忽略这条消息。",
			want: "362185",
		},
		{
			name:    "订单号不当验证码",
			subject: "【京东】您的订单已签收",
			text:    "订单 2837461928 已由本人签收，感谢您在京东购物。",
			want:    "",
		},
		{
			name:    "车次号不当验证码",
			subject: "【铁路12306】购票成功通知",
			text:    "您已成功购买 11 月 12 日 G1024 次列车车票，北京南 08:00 开。",
			want:    "",
		},
		{
			name:    "关键词在主题、验证码在正文",
			subject: "验证码",
			text:    "您的验证码是 4402，10 分钟内有效。",
			want:    "4402",
		},
		{
			name:    "中文输入以下数字",
			subject: "【栖影 HDHaven】邮箱绑定确认",
			text:    "您好：\n\n您正在绑定栖影 HDHaven 邮箱，请在网页中输入以下数字：\n\n130389\n\n该数字 10 分钟内有效，请勿告知他人。",
			want:    "130389",
		},
		{
			name:    "HTML 去空格后验证码紧跟大写单词",
			subject: "Your confirmation code to lift the transfer lock",
			text:    "Your confirmation code is:510862The code is valid for 15 minutes.",
			want:    "510862",
		},
		{
			name:    "Grok 连字符验证码",
			subject: "Grok sign-in code: 501-126",
			text:    "Grok sign-in code: 501-126",
			want:    "501-126",
		},
		{
			name:    "8 位分组验证码不能被截断",
			subject: "Your sign-in code",
			text:    "Your sign-in code: 1234-5678",
			want:    "1234-5678",
		},
		{
			name:    "code-first 分组验证码",
			subject: "",
			text:    "501-126 is your sign-in code",
			want:    "501-126",
		},
		{
			name:    "连字符分组验证码独立成行",
			subject: "Your sign-in code",
			text:    "Grok sign-in code:\n\n501-126\n\nIgnore this email if you did not request it.",
			want:    "501-126",
		},
		{
			name:    "证书码这类字母数字混合",
			subject: "Your login code",
			text:    "Your one-time code: A1B2C3",
			want:    "A1B2C3",
		},
		{
			name:    "营销邮件整封信是一行，不能把显卡型号当验证码",
			subject: "DLSS 5 Comes to Hogwarts Legacy, War Thunder and Where Winds Meet",
			text: "Powered by 2X faster AI model - available on GeForce RTX and RTX Spark. " +
				"To redeem, download the Perplexity Windows app and enter promo code PERPLEXITYRTX in settings. " +
				"Dynamic Multi Frame Generation and Ray Reconstruction. The GeForce 8800 GTX turns 20! " +
				"Celebrate its gaming and CUDA legacy with GeForce Rewards.",
			want: "",
		},
		{
			name:    "zip code 后面的数字不当验证码",
			subject: "Delivery update",
			text:    "Your zip code 94103 is eligible for same-day delivery.",
			want:    "",
		},
		{
			name:    "promo code 后面的字母数字不当验证码",
			subject: "Limited offer",
			text:    "Use promo code RTX2024 at checkout to save 20%.",
			want:    "",
		},
		{
			name:    "error code 后面的数字不当验证码",
			subject: "Service alert",
			text:    "The service stopped with error code 5001. Please retry later.",
			want:    "",
		},
		{
			name:    "QR code 后面的数字不当验证码",
			subject: "Event check-in",
			text:    "Scan the QR code 8675309 to check in at the entrance.",
			want:    "",
		},
		{
			name:    "邮箱地址里的字母数字不当验证码",
			subject: "Your verification code",
			text:    "Your verification code was sent to user@abc12.example.com.",
			want:    "",
		},
		{
			name:    "主题里的时间戳不能抢走正文的验证码",
			subject: "您的临时验证码 222135",
			text:    "请输入以下验证码完成登录：739204 该验证码 10 分钟内有效。",
			want:    "739204",
		},
		{
			name:    "Spaceship 新设备警报：验证码单独一行、离关键词很远",
			subject: "安全警报：检测到新设备或新位置登录尝试",
			text: "检测到来自新设备或新位置的登录尝试\r\n\r\n你好，Guanquan，\r\n\r\n" +
				"只需将临时验证码复制并粘贴到 Spaceship 网站上的验证表单中。\r\n\r\ne24df7\r\n\r\n" +
				"该代码将在发出请求后三十分钟失效。\r\n\r\n用户名：\r\n\r\n1506662962",
			want: "e24df7",
		},
		{
			name:    "独立成行的 4 位纯数字不当验证码",
			subject: "",
			text:    "请输入临时验证码以继续\n\n8800\n\n2026",
			want:    "",
		},
		{
			name:    "日语 コード「」",
			subject: "ログイン",
			text:    "ログインするにはコード「208853」を使用してください",
			want:    "208853",
		},
		{
			name:    "日语 認証コード",
			subject: "認証コードのお知らせ",
			text:    "認証コード: 482913 有効期限は10分です。",
			want:    "482913",
		},
		{
			name:    "日语 クーポンコード不当验证码",
			subject: "キャンペーンのお知らせ",
			text:    "クーポンコード「208853」を使用して割引を受けましょう",
			want:    "",
		},
		{
			name: "多行优惠券不会触发独立成行的验证码",
			text: "クーポンコード：\n\n208853",
		},
		{
			name: "促销关键词所在行包含数字时也不触发",
			text: "クーポンコード：10% OFF\n\n208853",
		},
		{
			name:    "正文缺失验证码时不能把纯数字主题当成验证码",
			subject: "208853",
			text:    "Your verification code cannot be displayed.",
		},
		{
			name: "日语验证码仍可独立成行",
			text: "認証コード：\n\n208853",
			want: "208853",
		},
		{
			name:    "Altare 验证码在关键词前面",
			subject: "128419 is your Altare confirmation code",
			text:    "Altare\n\nConfirm linking a phone\n\nHi ALXJH, enter this code in the Altare console to confirm linking a phone. This authorizes a phone to verify your Altare account.\n\n    128419\n    (Expires in 10 minutes)",
			want:    "128419",
		},
		{
			name:    "confirmation code 关键词后置",
			subject: "Your confirmation code",
			text:    "Your confirmation code is 735921.",
			want:    "735921",
		},
		{
			name:    "order confirmation number 不当验证码",
			subject: "Order update",
			text:    "Invoice 20261234 is your order confirmation reference.",
			want:    "",
		},
		{
			name:    "空内容",
			subject: "",
			text:    "",
			want:    "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractVerificationCode(tc.subject, tc.text); got != tc.want {
				t.Fatalf("extractVerificationCode(%q, %q) = %q, want %q", tc.subject, tc.text, got, tc.want)
			}
		})
	}
}

func TestVerificationCodeLongBodyStaysFast(t *testing.T) {
	long := make([]rune, 0, 20000)
	for i := 0; i < 20000; i++ {
		long = append(long, '填')
	}
	if got := extractVerificationCode("验证码", string(long)); got != "" {
		t.Fatalf("expected empty code for filler text, got %q", got)
	}
}
func BenchmarkVerificationScan(b *testing.B) {
	for _, tc := range []struct{ name, subject, body string }{
		{"newsletter", "Activity 2026", strings.Repeat("This week 2026 brings more news and releases.\r\n", 200)},
		{"no_digits", "Weekly update", strings.Repeat("No announcements this week.\n", 320)},
		{"dated_subject", "Weekly update 2026", strings.Repeat("No announcements this week.\n", 250)},
		{"fullwidth_punctuation", "通知", strings.Repeat("您的订单已经送达，请确认收货。\n", 400)},
		{"subject_code", "验证码：１２３４５６", strings.Repeat("您好，请确认是否由您本人操作。\n", 400)},
		{"early_code", "Sign in", "Verification code: 583921\r\n" + strings.Repeat("Footer\r\n", 1000)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				extractVerificationCode(tc.subject, tc.body)
			}
		})
	}
}
func TestVerificationScanKeywordFamilies(t *testing.T) {
	for _, keyword := range []string{"绑定确认", "输入以下数字", "临时口令", "登录码", "一時パスワード", "確認コード", "One-Time Password", "OTP", "Passcode", "SIGN-IN CODE"} {
		if got := extractVerificationCode("", keyword+"\r\n\r\n234561"); got != "234561" {
			t.Errorf("%q: got %q", keyword, got)
		}
	}
	if got := extractVerificationCode("Verification code: 345612", strings.Repeat("正文", 4100)); got != "345612" {
		t.Errorf("subject fallback: %q", got)
	}
	if got := extractVerificationCode("", "Verification code\r\n"+strings.Repeat("\r\n", 8)+"987654"); got != "" {
		t.Errorf("after standalone limit: %q", got)
	}
}

func TestVerificationHintRetainsContextRules(t *testing.T) {
	for _, keyword := range []string{"确认码", "填写以下数字", "绑定确认", "一次性口令", "セキュリティコード", "ワンタイムパスワード", "verification CoDe", "otP", "one-time PaſſWORD", "sign-in code", "enter the code to verify your login"} {
		if got := extractVerificationCode("", keyword+" 123456"); got != "123456" {
			t.Errorf("%q: got %q", keyword, got)
		}
	}
	if got := extractVerificationCode("", "OTP\n\nA1234"); got != "A1234" {
		t.Errorf("standalone: %q", got)
	}
	if got := extractVerificationCode("", "クーポンコード 123456"); got != "" {
		t.Errorf("promotion: %q", got)
	}
}

func TestVerificationCodeBodySubjectBoundary(t *testing.T) {
	for _, tc := range []struct{ body, subject, want string }{
		{"OTP", " X5678 ", ""},
		{"OTP" + strings.Repeat("\n", 8) + " X5678 ", "", "X5678"},
		{"OTP" + strings.Repeat("\n", 9) + " X5678 ", "", ""},
		{"Verification code 123456", "OTP 765432", "123456"},
		{"\t\n", " OTP 765432\r\n", "765432"},
	} {
		if got := extractVerificationCode(tc.subject, tc.body); got != tc.want {
			t.Errorf("body=%q subject=%q got=%q want=%q", tc.body, tc.subject, got, tc.want)
		}
	}
}

func TestVerificationCodeKeepsAddressAndURLDigitsOutOfBadges(t *testing.T) {
	for _, body := range []string{
		"Your verification code was sent to 123456@example.org",
		"OTP sent to abc12+tag@example.org",
		"OTP for user@foo-123456.org",
		"123456@example.org requested a sign-in code",
		"Enter the code to verify your account 123456@example.org",
		"Visit https://example.org/?otp=123456",
		"Visit https://example.org/?login-otp=123456",
		"OTP: https://example.org/v/654321",
		"https://example.org/?otp=123456\n\n654321",
		"Write to otp@example.org\n\n654321",
	} {
		if got := extractVerificationCode("Login code: 765432", body); got != "765432" {
			t.Errorf("%q got %q", body, got)
		}
	}
	for _, tc := range []struct{ body, want string }{
		{"你好，a@example.org，验证码=857149", "857149"}, {"验证码=857149", "857149"}, {"verification code-1234", "1234"}, {"Your code is 482913", "482913"},
		{"Your verification code: 482913,contact user@example.org", "482913"},
		{"Error code 5001. Your login code is 876543", "876543"},
		{"OTP 123456@example.org, 543210", "543210"},
		{"Your discount code is 653279", ""}, {"OTP: order=123456", ""},
	} {
		if got := extractVerificationCode("", tc.body); got != tc.want {
			t.Errorf("%q got %q want %q", tc.body, got, tc.want)
		}
	}
}

func TestVerificationCodeFullWidthDigitDetection(t *testing.T) {
	for _, text := range []string{"通知，确认：", "／：", "\xef\xbc", "\xef\xbc\x9a"} {
		if hasFullWidthDigit(text) {
			t.Errorf("false digit in %q", text)
		}
	}
	for r := '０'; r <= '９'; r++ {
		if !hasFullWidthDigit("通知，确认：" + string(r)) {
			t.Errorf("missed %q", r)
		}
	}
	if got := extractVerificationCode("验证码：９８７６５４", strings.Repeat("订单，请确认。\n", 400)); got != "987654" {
		t.Errorf("subject fallback=%q", got)
	}
	if got := extractVerificationCode("验证码：９８７６５４", "请确认，验证码：\n０１２３４５"); got != "012345" {
		t.Errorf("body priority=%q", got)
	}
}

func TestVerificationCodeVisualDigitGroups(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"Verification code: 012 345", "012345"},
		{"OTP: １\u20092\u2009３\u2009４\u20095\u20096", "123456"},
		{"您的驗證碼為 ０１２\u00a0３４５。", "012345"},
		{"登入驗證碼：\r\n\r\n** ０１ ２３ ４５ **", "012345"},
		{"認証コード：０９８７６５", "098765"},
		{"123\u202f456 is your verification code", "123456"},
		{"Enter the code to verify your account. 1 2 3 4 5 6", "123456"},
		{"Your login code: １２３-４５６", "123-456"},
		{"Verification code: 123 456 789", ""},
		{"Verification code: 1 2 3 4 5 6 7", ""},
		{"Verification code: 123 456@example.test", ""},
		{"Verification code sent to +1 123 456", ""},
		{"https://example.test/?otp=１２３４５６", ""},
		{"クーポンコード: １２３ ４５６", ""},
		{"Order number ０１２ ３４５", ""},
		{"OTP: 123\n456", ""},
	} {
		if got := extractVerificationCode("", tc.body); got != tc.want {
			t.Errorf("%q got=%q want=%q", tc.body, got, tc.want)
		}
	}
	if got := extractVerificationCode("安全碼：１２３４５６", "no code here"); got != "123456" {
		t.Errorf("subject fallback %q", got)
	}
}

func TestVerificationCodeTableInMailList(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	raw := "From: sender@example.test\r\nSubject: Login\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + `<p>Verification code</p><table><tr><td>0</td><td>1</td><td>2</td><td>3</td><td>4</td><td>5</td></tr></table>`
	msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	msg.MailboxID, msg.FolderID = mb.ID, reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	id, err := a.insertMessage(t.Context(), msg, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		page := getMailMessagePage(t, client, "/api/mail/"+endpoint+"?mailboxId="+mb.ID)
		assertMailMessageIDs(t, page.Items, []string{id})
		if got := page.Items[0].VerificationCode; got != "012345" {
			t.Errorf("%s code=%q text=%q", endpoint, got, msg.BodyText)
		}
	}
	var detail MailMessage
	if code := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != 200 || detail.IsRead || detail.VerificationCode != "012345" || detail.BodyText != msg.BodyText {
		t.Errorf("detail status=%d read=%t code=%q", code, detail.IsRead, detail.VerificationCode)
	}
	if _, err := a.db.Exec("UPDATE messages SET body_text='',snippet='OTP: 654 321' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	detail = MailMessage{}
	if code := client.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, &detail); code != 200 || detail.IsRead || detail.VerificationCode != "654321" {
		t.Errorf("snippet fallback status=%d read=%t code=%q", code, detail.IsRead, detail.VerificationCode)
	}
}
