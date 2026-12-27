package app

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/textproto"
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
		if protoErr.Code >= 400 && protoErr.Code < 500 {
			return fmt.Sprintf("SMTP 服务器暂时拒绝（%d），请稍后重试", protoErr.Code)
		}
		return fmt.Sprintf("SMTP 服务器拒绝（%d）", protoErr.Code)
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
