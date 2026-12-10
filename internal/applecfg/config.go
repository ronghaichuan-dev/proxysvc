// Package applecfg 提供 proxy-svc 物理机读取本机配置的纯工具函数。
// 只依赖 GoFrame 全局配置（g.Cfg），不引入 internal/util 主包
// （后者因 feishu.go/finance.go 依赖 dao，会把中心基础设施编译进物理机二进制）。
package applecfg

import (
	"context"

	g "github.com/gogf/gf/v2/frame/g"
)

// GetConfigString 获取字符串配置（优先环境变量），失败时返回默认值。
func GetConfigString(ctx context.Context, key, defaultValue string) string {
	val, err := g.Cfg().GetWithEnv(ctx, key)
	if err != nil {
		return defaultValue
	}
	return val.String()
}

// GetConfigInt 获取整数配置（优先环境变量），失败时返回默认值。
func GetConfigInt(ctx context.Context, key string, defaultValue int) int {
	val, err := g.Cfg().GetWithEnv(ctx, key)
	if err != nil {
		return defaultValue
	}
	return val.Int()
}

// GetConfigBool 获取布尔配置（优先环境变量），失败时返回默认值。
func GetConfigBool(ctx context.Context, key string, defaultValue bool) bool {
	val, err := g.Cfg().GetWithEnv(ctx, key)
	if err != nil {
		return defaultValue
	}
	return val.Bool()
}
