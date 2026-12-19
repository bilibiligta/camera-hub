// camera-hub 核心模块。
// 依赖策略：仅使用 Go 标准库，保证 go build ./... 在离线环境可直接通过。
// 需要扩展时可在go get 后在此声明第三方依赖；当前版本刻意不引入任何外部模块。
module camera-hub

go 1.21
