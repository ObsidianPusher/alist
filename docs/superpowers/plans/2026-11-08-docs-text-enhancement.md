# 文档 MCP 无向量增强实施计划

基于已确认方案，在 Markdown + Bleve 上增量实现；不自动改写旧文档，不增加依赖服务。保留 strict all/exact/path 语义以及 revision 校验。

1. TDD：为 frontmatter title/aliases/tags、旧文档标题回退、字段排序、中文短语边界写真实索引回归，观察 RED；复用现有 YAML 库解析并写入动态字段，按字段加权检索，观察 GREEN。
2. TDD：为普通 Markdown 内部链接、反向引用、失效链接、代码和越界链接过滤写回归；存储可重建的关系索引，查询时重新校验源文档 revision 和目标存在性。
3. TDD：新增 docs_context，以 path 为入口，支持 section_id、有限 depth、字符预算，返回带来源/revision 的上下文及直接关系；限制遍历和读取数量，循环去重。
4. 复用当前 IndexStatus，不重复建设已有重建状态接口；补固定检索用例作为评测基线，运行 go test ./... 及 docs/mcp race，独立审查，维护本地与 AList 实现文档。

## 验证重点

- 元数据不混入正文，不跨 alias 数组元素拼接中文短语；现有索引可通过正常 rebuild 增量写入动态字段。
- metadata 移除、移动、删除后清除旧命中；全局/路径前缀一致。
- 关系不采纳代码、外部 URL、图片、fragment-only 或越出根目录的链接；相对路径/URL 编码正确处理。
- 重复/循环关系去重，陈旧索引不暴露旧引用；缺失目标可识别，原文不变。
- 上下文字符预算含分隔符，所有返回内容有路径、section、revision；明确截断或遍历上限。
