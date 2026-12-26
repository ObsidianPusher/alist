import { Box, Button, FormControl, FormLabel, Heading, HStack, Input, Switch as HopeSwitch, Text, Textarea, VStack } from "@hope-ui/solid"
import { createSignal, For, onMount, Show } from "solid-js"
import { FolderChooseInput, MaybeLoading } from "~/components"
import { getMCPConfig, resetMCPToken, saveMCPConfig, type MCPConfig } from "~/api/admin/mcp"
import { useFetch, useManageTitle, useUtil } from "~/hooks"
import { handleResp, notify } from "~/utils"

const endpoint = () => `${window.location.origin}${window.location.pathname.split("/@manage")[0]}/mcp`
const tuningFields = [
  { key: "context_budget_chars", label: "关联文档上下文（字符）", max: 16000, help: "默认 8000；docs_context 未传 budget_chars 时使用，当前文档与关联文档共用此预算。" },
  { key: "maintenance_interval_minutes", label: "自动维护间隔（分钟）", max: 153722867, help: "默认 60 分钟；定时后台全量维护，严格串行。编辑仅立即更新受影响文档的索引，不触发全量扫描。" },
  { key: "query_budget_chars", label: "搜索拼接上下文（字符）", max: 4000, help: "默认 1600；docs_query 开启 include_context 且未传 budget_chars 时使用，不限制结果摘要。" },
  { key: "chunk_chars", label: "分块大小（字符）", max: 16000, help: "默认 1200；搜索与章节读写共用。修改后后台重建索引，旧 section_id 需重新查询。" },
  { key: "default_search_limit", label: "默认搜索条数", max: 10, help: "默认 5 条；docs_query 未传 limit 时使用，最多 10 条。" },
] as const
const snippets = (token: string) => ({
  codex: `export ALIST_MCP_TOKEN='${token}'\n\n# ~/.codex/config.toml\n[mcp_servers.alist_docs]\nurl = "${endpoint()}"\nbearer_token_env_var = "ALIST_MCP_TOKEN"`,
  claude: `claude mcp add --transport http alist-docs '${endpoint()}' --header 'Authorization: Bearer ${token}' --scope user`,
  json: JSON.stringify({ mcpServers: { alist_docs: { type: "http", url: endpoint(), headers: { Authorization: `Bearer ${token}` } } } }, null, 2),
})

const MCPSettings = () => {
  useManageTitle("manage.sidemenu.mcp")
  const { copy } = useUtil()
  const [config, setConfig] = createSignal<MCPConfig>({ enabled: false, docs_root: "/", default_read_bytes: "4096", max_read_bytes: "1048576", max_write_bytes: "1048576", history_limit: "50", context_budget_chars: "8000", query_budget_chars: "1600", chunk_chars: "1200", default_search_limit: "5", maintenance_interval_minutes: "60", token_configured: false })
  const [token, setToken] = createSignal("")
  const [loading, get] = useFetch(getMCPConfig)
  const refresh = async () => { const resp = await get(); handleResp(resp, setConfig) }
  onMount(refresh)
  const change = (key: keyof MCPConfig, value: string | boolean) => setConfig((old) => ({ ...old, [key]: value }))
  const save = async () => {
    const c = config()
    const resp = await saveMCPConfig({ enabled: c.enabled, docs_root: c.docs_root, default_read_bytes: Number(c.default_read_bytes), max_read_bytes: Number(c.max_read_bytes), max_write_bytes: Number(c.max_write_bytes), history_limit: Number(c.history_limit), context_budget_chars: Number(c.context_budget_chars), query_budget_chars: Number(c.query_budget_chars), chunk_chars: Number(c.chunk_chars), default_search_limit: Number(c.default_search_limit), maintenance_interval_minutes: Number(c.maintenance_interval_minutes) })
    handleResp(resp, (next) => { setConfig(next); notify.success("MCP 配置已保存并立即生效") })
  }
  const rotate = async () => {
    if (!window.confirm("重新生成 Token 后，旧 Token 会立即失效。确认继续？")) return
    const resp = await resetMCPToken()
    handleResp(resp, async ({ token }) => { setToken(token); await refresh(); notify.success("Token 已生成，仅在此处显示一次") })
  }
  return <MaybeLoading loading={loading()}><VStack w="$full" alignItems="start" spacing="$4">
    <Box w="$full" p="$4" borderRadius="$xl" border="1px solid $neutral5">
      <HStack justifyContent="space-between" w="$full" mb="$4"><VStack alignItems="start"><Heading>MCP 文档服务</Heading><Text color="$neutral11">保存后立即热加载；地址自动使用当前访问域名。</Text></VStack><HStack><Button variant="outline" onClick={refresh}>刷新</Button><Button variant="outline" colorScheme="warning" onClick={rotate}>生成 / 重置 Token</Button><Button colorScheme="accent" onClick={save}>保存</Button></HStack></HStack>
      <VStack alignItems="stretch" spacing="$3"><FormControl><FormLabel>启用 MCP</FormLabel><HopeSwitch checked={config().enabled} onChange={(e: any) => change("enabled", e.currentTarget.checked)} /></FormControl><FormControl><FormLabel>文档目录（从挂载目录选择）</FormLabel><FolderChooseInput onlyFolder value={config().docs_root} onChange={(value) => change("docs_root", value)} /></FormControl><FormControl><FormLabel>MCP 地址</FormLabel><Input readOnly value={endpoint()} /></FormControl><FormControl><FormLabel>单次读取上限（字节）</FormLabel><Input type="number" value={config().max_read_bytes} onInput={(e) => change("max_read_bytes", e.currentTarget.value)} /></FormControl><FormControl><FormLabel>单次写入上限（字节）</FormLabel><Input type="number" value={config().max_write_bytes} onInput={(e) => change("max_write_bytes", e.currentTarget.value)} /></FormControl><FormControl><FormLabel>历史版本数</FormLabel><Input type="number" value={config().history_limit} onInput={(e) => change("history_limit", e.currentTarget.value)} /></FormControl></VStack>
      <FormControl mt="$3"><FormLabel>默认读取大小（字节）</FormLabel><Input type="number" min={1} step={1} value={config().default_read_bytes} onInput={(e) => change("default_read_bytes", e.currentTarget.value)} /><Text color="$neutral11">默认 4096；docs_read 未传 limit 时使用，且不超过单次读取上限。</Text></FormControl>
      <For each={tuningFields}>{(field) => <FormControl mt="$3"><FormLabel>{field.label}</FormLabel><Input type="number" min={1} max={field.max} step={1} value={config()[field.key]} onInput={(e) => change(field.key, e.currentTarget.value)} /><Text color="$neutral11" fontSize="$sm">{field.help}</Text></FormControl>}</For>
      <Show when={config().index_status}>{(status) => <Box mt="$4" p="$3" borderRadius="$lg" bg="$neutral2"><Text fontWeight="$semibold">文档库维护状态</Text><Text color="$neutral11">{status.running ? "正在维护" : "最近维护完成"}：扫描 {status.scanned}，已规范化 {status.normalized}，文档 {status.documents}，分块 {status.chunks}，失败 {status.failed}</Text></Box>}</Show>
    </Box>
    <Show when={token()}>{() => { const s = snippets(token()); return <Box w="$full" p="$4" borderRadius="$xl" border="1px solid $warning7"><Heading mb="$2">请立即复制 Token 与客户端配置</Heading><Text mb="$3">关闭或刷新页面后不会再次显示该 Token。</Text><FormControl mb="$3"><FormLabel>Token</FormLabel><HStack><Input readOnly value={token()} /><Button onClick={() => copy(token())}>复制</Button></HStack></FormControl><FormControl mb="$3"><FormLabel>Codex CLI</FormLabel><Textarea readOnly rows={6} value={s.codex} /><Button mt="$2" onClick={() => copy(s.codex)}>复制 Codex 配置</Button></FormControl><FormControl mb="$3"><FormLabel>Claude Code CLI</FormLabel><Textarea readOnly rows={3} value={s.claude} /><Button mt="$2" onClick={() => copy(s.claude)}>复制 Claude 配置</Button></FormControl><FormControl><FormLabel>通用 JSON</FormLabel><Textarea readOnly rows={7} value={s.json} /><Button mt="$2" onClick={() => copy(s.json)}>复制 JSON 配置</Button></FormControl></Box> }}</Show>
  </VStack></MaybeLoading>
}
export default MCPSettings
