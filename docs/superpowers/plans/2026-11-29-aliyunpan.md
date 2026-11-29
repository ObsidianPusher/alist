# 阿里云盘 Open 最小接入

按用户要求直接实施此前方案。首版假设单实例、一个授权只绑定一个挂载，支持自有应用 client_id/client_secret/refresh_token；或两项应用字段留空、使用 AList 官方应用 refresh_token，经固定官方令牌中转 POST 刷新；不实现登录页面、秒传、转码或持久化续传。

## 设计

新增 drivers/aliyundrive_open，复用 Storage、对象、目录/链接缓存和公共任务接口；drivers/all.go 注册。HTTP 客户端不自动重试写操作；读操作有限重试，明确令牌失效只刷新并重放一次。令牌轮换在账号客户端内串行，成功原子保存 Addition，保存失败保留新凭据待恢复，不重复消耗旧 refresh_token。采用 事务锁行和 Addition 字节比较避免覆盖已修改配置。只支持同盘操作，删除进回收站。

上传按已知长度串行流式分片，校验每个 PUT 状态与实际字节数，全部成功后 complete。首版拒绝覆盖已有同名对象（包括零字节），需在公共 Put 破坏性预处理前做可选驱动检查。异步操作有限轮询；返回失败或不确定状态，不虚报完成。

## 执行顺序

1. 先写可观察行为测试：完整分页、循环 marker、短期下载 URL、鉴权/刷新竞争/持久化故障、变更与异步结果、分片字节与失败、覆盖保护。
2. 写最小实现并逐组运行测试。外部 HTTP 用 httptest，数据库使用临时 SQLite；不依赖真实账号。
3. 注册驱动，补管理员配置说明和真实账号验收边界。
4. go test ./...；go test -race ./drivers/aliyundrive_open ./internal/op；检查差异。真实应用联调由 live_test.go 显式选择，凭据置于仓库外私有目录，仅在唯一测试目录写入并移入回收站验证清理；不能用模拟测试替代。

## 文件职责

- meta.go：配置、注册、生命周期。
- client.go：HTTP、错误分类、令牌串行轮换与保存。
- driver.go/types.go：文件对象、分页、下载、基础变更、异步任务。
- upload.go：分片创建、PUT、刷新签名地址、complete。
- internal/op/storage.go：只更新 Addition、保留其他挂载配置，并报告冲突/错误；独立保存令牌的驱动在公共初始化只写状态。配置更新两阶段冻结轮换、数据库失败回滚，生命周期按存储 ID 串行。
- internal/driver/driver.go 和 internal/op/fs.go：可选覆盖检查，其他驱动行为不变。

## 必须验收的风险

配置变更与令牌刷新冲突不得静默覆盖；刷新网络超时不得盲目重试；写操作超时不得自动重放；上传失败不得执行 complete；覆盖拒绝发生在零字节删除前；Drop 取消进行中的请求。
