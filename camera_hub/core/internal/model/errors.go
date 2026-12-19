package model

import "errors"

// 全平台共享的哨兵错误。各层用 errors.Is 判断，避免字符串比较。
var (
	// ErrUnsupported 表示当前设备/适配器不支持该能力。
	ErrUnsupported = errors.New("unsupported capability")
	// ErrDisabled 表示操作被安全策略（一键安全停/默认安全态）拒绝。
	ErrDisabled = errors.New("disabled by safety policy")
	// ErrUnauthorized 表示缺少或错误的鉴权/会话上下文。
	ErrUnauthorized = errors.New("unauthorized")
	// ErrNotFound 表示设备或资源不存在。
	ErrNotFound = errors.New("device or resource not found")
	// ErrConflict 表示控制源冲突（已有其他控制源持有控制权）。
	ErrConflict = errors.New("control source conflict")
	// ErrRateLimited 表示冷却时间内重复指令被丢弃。
	ErrRateLimited = errors.New("command rate limited")
	// ErrFirstRun 表示尚未设置管理员账号，系统处于首次启动流程。
	ErrFirstRun = errors.New("first run: admin account not configured")
	// ErrAccountLocked 表示登录失败次数过多，账号被临时锁定。
	ErrAccountLocked = errors.New("account temporarily locked: too many failed login attempts")
	// ErrInvalidCredentials 表示用户名或密码错误。对外只给出笼统提示，不区分哪一个错误。
	ErrInvalidCredentials = errors.New("invalid username or password")
)
