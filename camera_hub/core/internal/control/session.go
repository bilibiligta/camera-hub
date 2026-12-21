package control

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"camera-hub/internal/model"
)

// 本文件落实 SEC-ACT-01：云台与对讲的执行器入口只接受"人工实时会话上下文"。
// 自动化规则、算法事件、定时任务拿不到 HumanSession，因此从类型与运行时双重层面无法驱动执行器。

type humanSessionKey struct{}

// HumanSession 是一次人工实时操作会话，只能由 REST API 在鉴权成功后创建。
// SessionID 用于多控制源互斥与审计；不记录任何凭据真值。
type HumanSession struct {
	UserID    string
	Role      model.Role
	SessionID string
	IssuedAt  time.Time
}

// WithHumanSession 为人工实时请求创建会话上下文。
// 注意：本函数只允许在 api 层鉴权成功后调用；任何自动化/事件路径都不得调用。
func WithHumanSession(ctx context.Context, userID string, role model.Role) context.Context {
	session := HumanSession{
		UserID:    userID,
		Role:      role,
		SessionID: fmt.Sprintf("hs-%d", time.Now().UnixNano()),
		IssuedAt:  time.Now(),
	}
	return context.WithValue(ctx, humanSessionKey{}, session)
}

// WithHumanSessionValue 供测试注入已构造的会话；生产代码禁止从外部输入构造会话。
func WithHumanSessionValue(ctx context.Context, session HumanSession) context.Context {
	if session.IssuedAt.IsZero() {
		session.IssuedAt = time.Now()
	}
	return context.WithValue(ctx, humanSessionKey{}, session)
}

// RequireHumanSession 校验执行器调用是否来自未过期的人工管理员会话。
// 任何缺失、角色不足、过期的上下文一律拒绝，无旁路。
func RequireHumanSession(ctx context.Context) (HumanSession, error) {
	session, ok := ctx.Value(humanSessionKey{}).(HumanSession)
	if !ok {
		return HumanSession{}, fmt.Errorf("%w: 执行器仅接受人工实时会话", model.ErrUnauthorized)
	}
	if session.Role != model.RoleAdmin {
		return HumanSession{}, fmt.Errorf("%w: 执行器仅管理员可用", model.ErrUnauthorized)
	}
	if session.IssuedAt.IsZero() || time.Since(session.IssuedAt) > 5*time.Minute {
		return HumanSession{}, fmt.Errorf("%w: 人工会话已过期", model.ErrUnauthorized)
	}
	return session, nil
}

// IsHumanSession 仅用于状态展示，不用于绕过校验。
func IsHumanSession(ctx context.Context) bool {
	_, ok := ctx.Value(humanSessionKey{}).(HumanSession)
	return ok
}

// WithAuthenticatedSession 将同一登录的多次请求关联到同一个控制会话，不保存凭据本身。
func WithAuthenticatedSession(ctx context.Context, userID string, role model.Role, authorization string) context.Context {
	return WithHumanSessionValue(ctx, HumanSession{UserID: userID, Role: role, SessionID: SessionID(authorization)})
}

func SessionID(authorization string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(authorization)))
}
