// Package router 负责 proxy-svc 的 HTTP 路由注册与服务端 TLS 装配。
package router

import (
	"net/http"

	applecontroller "proxy-svc/internal/controller/apple"
	"proxy-svc/internal/service"
	"proxy-svc/internal/util/logger"
)

// InitRouter 构造 proxy-svc 的 http.Handler，并注册 invoke / healthz 路由。
// agent 实现通过 service.AppleAgent() 获取，入口不直接依赖 logic 包。
// 本次调整：启动阶段从 handler 读取实际路由清单并逐行打印，避免只有一行启动日志、无法确认接口是否注册。
func InitRouter() (http.Handler, error) {
	agent := service.AppleAgent()
	handler, err := applecontroller.NewHTTPHandlerWithKeys(agent, agent.CompanyId(), agent.AgentKeyStore(), agent.RequireSignature())
	if err != nil {
		return nil, err
	}
	logger.Info("[AppleAgent] HTTP routes:")
	for _, route := range handler.Routes() {
		logger.Infof("[AppleAgent]   %-6s %s", route.Method, route.Path)
	}
	return handler, nil
}
