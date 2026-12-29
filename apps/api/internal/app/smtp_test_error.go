package app

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
)

// smtpTestErrorMessage 把 SMTP 测试的底层错误归成几类固定文案，避免回显
// 内部主机、端口及连接状态（可被用来探测内网端口）。
func smtpTestErrorMessage(err error) string {
	// DATA 已发出，缺少最终确认时不能建议立即重试。
	if errors.Is(err, errDeliveryUnknown) {
		return "SMTP 投递结果未知，请先检查收件箱和垃圾邮件，避免重复发送"
	}
	var protoErr *textproto.Error
	if errors.As(err, &protoErr) {
		if protoErr.Code == 535 || protoErr.Code == 534 || protoErr.Code == 530 {
			return "SMTP 认证失败"
		}
		// 仅识别与主状态码同类的完整增强状态码，绝不转发中继附带的文本。
		status, _, _ := strings.Cut(strings.TrimSpace(protoErr.Msg), " ")
		if protoErr.Code >= 500 && protoErr.Code < 600 {
			switch status {
			case "5.1.1":
				return fmt.Sprintf("SMTP 收件地址不存在（%d），请核对测试邮箱", protoErr.Code)
			case "5.2.2":
				return fmt.Sprintf("SMTP 收件邮箱已满（%d），请清理空间或更换测试邮箱", protoErr.Code)
			case "5.3.4":
				return fmt.Sprintf("SMTP 测试邮件超过大小上限（%d），请检查邮件模板和中继限制", protoErr.Code)
			case "5.7.1":
				return fmt.Sprintf("SMTP 服务器拒绝（%d），请检查发件身份和中继投递权限", protoErr.Code)
			}
		}
		if protoErr.Code >= 400 && protoErr.Code < 500 {
			if status == "4.2.2" {
				return fmt.Sprintf("SMTP 收件邮箱已满（%d），请稍后重试或更换测试邮箱", protoErr.Code)
			}
			return fmt.Sprintf("SMTP 服务器暂时拒绝（%d），请稍后重试", protoErr.Code)
		}
		return fmt.Sprintf("SMTP 服务器拒绝（%d）", protoErr.Code)
	}
	// sendSMTPWithSTARTTLS 在中继未声明 STARTTLS 时返回固定错误。
	if err != nil && err.Error() == "smtp server does not support STARTTLS" {
		return "SMTP 服务器未提供 STARTTLS，请核对中继端口和 TLS 配置"
	}
	var recordErr tls.RecordHeaderError
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &recordErr) || errors.As(err, &certErr) {
		return "SMTP TLS 握手失败"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return "无法连接 SMTP 服务器"
	}
	return "SMTP 测试失败"
}
