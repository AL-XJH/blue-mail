//go:build !unix

package catalog

import "os"

// 非 Unix 平台不支持以同样方式持久化目录项，保持发布行为不变。
func syncDirectory(*os.Root) error { return nil }
