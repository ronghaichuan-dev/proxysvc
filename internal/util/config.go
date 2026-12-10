package util

import (
	"context"

	g "github.com/gogf/gf/v2/frame/g"
)

// GetConfigString 获取字符串类型的配置值（优先读取环境变量），供 httpclient 读取本机配置。
// 本文件在独立 proxy-svc 项目中只保留这一项本地配置读取能力。
func GetConfigString(ctx context.Context, key string, defaultValue string) string {
	val, err := g.Cfg().GetWithEnv(ctx, key)
	if err != nil {
		return defaultValue
	}
	return val.String()
}
