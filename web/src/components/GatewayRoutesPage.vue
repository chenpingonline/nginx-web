<script setup lang="ts">
import { computed, reactive, ref, watch, onMounted, onBeforeUnmount } from "vue";
import { PhArrowClockwise, PhPlusCircle, PhArrowSquareOut, PhCaretRight } from "@phosphor-icons/vue";
import { request, jsonBody, errorMessage } from "../api";
import AppSelect from "./AppSelect.vue";
import HelpHint from "./HelpHint.vue";
import type { GatewayRoute } from "../types";
const props = defineProps<{ routes: GatewayRoute[]; busy: boolean }>();
const emit = defineEmits<{ refresh: []; updated: [GatewayRoute] }>();
const open = ref(false), saving = ref(false), error = ref(""), editing = ref("");
const actionError = ref("");
type DiscoveredApp = { app: string; entry: string; name: string; path: string; target: string; gateway_url?: string; recommended_mode?: "native" | "subpath"; note: string; existing: boolean };
const discovering = ref(false), discoveryError = ref(""), search = ref("");
const discovery = ref<{ entries: DiscoveredApp[]; unreadable: number }>({ entries: [], unreadable: 0 });
const matches = (...values: string[]) => values.join(" ").toLowerCase().includes(search.value.trim().toLowerCase());
const accessLabels = { builtin: "原生入口", original: "原链接", adapted: "自动修正" } as const;
type AccessType = keyof typeof accessLabels;
const typeFilter = ref<AccessType | "all">("all");
const filtering = computed(() => Boolean(search.value.trim()) || typeFilter.value !== "all");
const routeType = (route: GatewayRoute): AccessType => (route.compatibility || route.use_gateway_base || route.page_fallback) ? "adapted" : "original";
const appType = (app: DiscoveredApp): AccessType => {
  if (app.gateway_url) return "builtin";
  return app.recommended_mode === "native" ? "original" : "adapted";
};
const matchesType = (type: AccessType) => typeFilter.value === "all" || typeFilter.value === type;
const visibleRoutes = computed(() => props.routes.filter(r => matchesType(routeType(r)) && matches(r.name, r.path, r.target)));
const discoveredApps = computed(() => discovery.value.entries.filter(item =>
  !item.existing && matchesType(appType(item)) && matches(item.name, item.app, item.path, item.target, item.gateway_url || "")));
const groups = computed(() => [
  { id: "connected", title: "已接入", routes: visibleRoutes.value, apps: discoveredApps.value.filter(item => item.gateway_url) },
  { id: "pending", title: "待接入", routes: [], apps: discoveredApps.value.filter(item => !item.gateway_url) },
] as const);
const expanded = reactive({ connected: true, pending: false });
const searchExpanded = reactive({ connected: true, pending: true });
watch([search, typeFilter], () => { searchExpanded.connected = true; searchExpanded.pending = true; });
const expansion = computed(() => filtering.value ? searchExpanded : expanded);
let discoveryController: AbortController | undefined;
async function discover() {
  discoveryController?.abort();
  const controller = new AbortController();
  discoveryController = controller;
  discovering.value = true;
  discoveryError.value = "";
  try {
    const result = await request<typeof discovery.value>("/gateway-apps", {signal: controller.signal});
    if (!controller.signal.aborted) discovery.value = result;
  } catch (e) { if (!controller.signal.aborted) discoveryError.value = errorMessage(e); }
  finally { if (!controller.signal.aborted) discovering.value = false; }
}
onMounted(discover);
onBeforeUnmount(() => discoveryController?.abort());
function refresh() { emit("refresh"); void discover(); }
function useDiscovered(item: DiscoveredApp) {
  show({ ...blank(), name: item.name, path: item.path, target: item.target, compatibility: item.recommended_mode === "native" ? "" : "subpath" });
}
function close() { if (!saving.value) { cancelProbe(); open.value = false; error.value = ""; } }
const blank = (): GatewayRoute => ({ id: "", name: "", path: "", target: "http://127.0.0.1:8080", enabled: true, use_gateway_base: false, page_fallback: false, trust_first_certificate: false, tls_fingerprint: "", tls_trust_target: "", compatibility: "subpath" });
const form = reactive(blank());
const exampleGatewayPath = computed(() => `/app/nginx-web/proxy/${form.path || "sun-panel"}/`);
const autoFixLinks = computed({
  get: () => form.compatibility === "ikuai-v4" || form.compatibility === "subpath",
  set: (enabled: boolean) => { form.compatibility = enabled ? "subpath" : ""; },
});
type PageAdvice = { auto_fix_links: boolean | null; use_gateway_base: boolean | null; page_fallback: boolean | null };
type ProbeResult = { advice?: PageAdvice; code: string; message: string; target: string; http_status?: number; can_trust: boolean; certificate?: { subject: string; issuer: string; fingerprint: string; not_before: string; not_after: string; names: string[] } };
const probing = ref(false), probeResult = ref<ProbeResult | null>(null);
const advancedSettings = ref<HTMLDetailsElement>();
const advice = computed(() => probeResult.value?.advice);
const hasAdvice = computed(() => !!advice.value && Object.values(advice.value).some(v => v != null));
const adviceDiffers = computed(() => {
  const a = advice.value;
  return !!a && ((a.auto_fix_links != null && a.auto_fix_links !== autoFixLinks.value)
    || (a.use_gateway_base != null && a.use_gateway_base !== !!form.use_gateway_base)
    || (a.page_fallback != null && a.page_fallback !== !!form.page_fallback));
});
function adviceLabel(value: boolean | null) {
  return value == null ? "需手动判断" : value ? "建议开启" : "建议关闭";
}
function applyAdvice() {
  const a = advice.value;
  if (!a) return;
  if (a.auto_fix_links != null && a.auto_fix_links !== autoFixLinks.value) autoFixLinks.value = a.auto_fix_links;
  if (a.use_gateway_base != null) form.use_gateway_base = a.use_gateway_base;
  if (a.page_fallback != null) form.page_fallback = a.page_fallback;
}
let probeGeneration = 0, probeController: AbortController | undefined;
function cancelProbe() { probeGeneration++; probeController?.abort(); probing.value = false; }
watch([() => form.target, () => form.path, () => form.tls_fingerprint], () => {
  cancelProbe(); probeResult.value = null;
}, { flush: "sync" });
watch(() => form.target, target => {
  if (form.tls_trust_target !== target.trim().replace(/\/+$/, "")) { form.tls_fingerprint = ""; form.tls_trust_target = ""; }
});
onBeforeUnmount(cancelProbe);
async function probe() {
  cancelProbe(); probeResult.value = null; const generation = probeGeneration;
  probeController = new AbortController(); probing.value = true;
  try {
    const result = await request<ProbeResult>("/gateway-probe", { method: "POST", body: jsonBody(form), signal: probeController.signal });
    if (generation !== probeGeneration) return;
    probeResult.value = result;
    if (result.advice && advancedSettings.value) advancedSettings.value.open = true;
  } catch (e) {
    if (generation === probeGeneration) probeResult.value = { code: "request_failed", message: errorMessage(e), target: form.target, can_trust: false };
  } finally { if (generation === probeGeneration) probing.value = false; }
}
function trustCertificate() {
  const result = probeResult.value;
  if (!result?.can_trust || !result.certificate || result.target !== form.target.trim().replace(/\/+$/, "")) return;
  if (!confirm(`信任 ${result.target} 当前返回的证书？\nSHA-256：${result.certificate.fingerprint}\n仅对本条网关生效，以指纹校验替代证书颁发机构和名称校验；证书更换后将拒绝连接。保存后生效。`)) return;
  form.trust_first_certificate = false;
  form.tls_fingerprint = result.certificate.fingerprint;
  form.tls_trust_target = result.target;
  void probe();
}
function clearTrust() { cancelProbe(); form.tls_fingerprint = ""; form.tls_trust_target = ""; probeResult.value = null; }
function certificateDate(value: string) { return new Date(value).toLocaleString("zh-CN"); }
const entry = (path: string) => `${location.origin}/app/nginx-web/proxy/${path}/`;
const routeAdvancedOnOpen = ref(false);
function show(route?: GatewayRoute) {
  routeAdvancedOnOpen.value = !!(route?.use_gateway_base || route?.page_fallback);
  cancelProbe();
  Object.assign(form, blank(), route ? { ...route, compatibility: route.compatibility || "" } : {});
  probeResult.value = null;
  editing.value = route?.id ?? "";
  actionError.value = "";
  error.value = "";
  open.value = true;
}
async function save() {
  if (probing.value) return;
  cancelProbe();
  saving.value = true; error.value = "";
  try {
    await request(`/gateway-routes${editing.value ? `/${editing.value}` : ""}`, { method: editing.value ? "PUT" : "POST", body: jsonBody(form) });
    open.value = false; refresh();
  } catch (e) { error.value = errorMessage(e); }
  finally { saving.value = false; }
}
async function toggleEnabled(route: GatewayRoute, event: Event) {
  const checkbox = event.currentTarget as HTMLInputElement;
  const enabled = checkbox.checked;
  saving.value = true;
  actionError.value = "";
  try {
    const updated = await request<GatewayRoute>(`/gateway-routes/${route.id}`, { method: "PATCH", body: jsonBody({ enabled }) });
    emit("updated", updated);
  } catch (e) {
    checkbox.checked = route.enabled;
    actionError.value = errorMessage(e);
  } finally { saving.value = false; }
}
async function remove(route: GatewayRoute) {
  if (!confirm(`将「${route.name}」从网关配置中删除？删除后立即停止转发。`)) return;
  saving.value = true; actionError.value = "";
  try { await request(`/gateway-routes/${route.id}`, {method: "DELETE"}); refresh(); }
  catch (e) { actionError.value = errorMessage(e); }
  finally { saving.value = false; }
}
</script>

<template>
  <div class="toolbar compact-rule-toolbar">
    <input v-model="search" class="input gateway-search" type="search" aria-label="搜索网关服务" placeholder="搜索服务名称、路径或端口" />
    <AppSelect v-model="typeFilter" class="select gateway-type-filter" aria-label="接入类型">
      <option value="all">全部接入类型</option>
      <option v-for="(label, type) in accessLabels" :key="type" :value="type">{{ label }}</option>
    </AppSelect>
    <span class="spacer"></span>
    <button class="button ghost" :disabled="busy || saving || discovering" @click="refresh"><PhArrowClockwise :size="16" aria-hidden="true" />{{ discovering ? '识别中…' : '刷新' }}</button>
    <button class="button primary" :disabled="busy || saving" @click="show()"><PhPlusCircle :size="17" aria-hidden="true" />添加网关服务</button>
  </div>
  <p class="gateway-intro">管理员可通过 fnConnect 访问内网服务。<span v-if="discovery.unreadable">{{ discovery.unreadable }} 个应用未能识别，可手动添加。</span></p>
  <p v-if="actionError || discoveryError" class="notice danger" role="alert">{{ actionError || discoveryError }}</p>
  <template v-for="group in groups" :key="group.id">
    <article v-if="group.routes.length || group.apps.length" class="card gateway-group">
      <h3><button type="button" class="gateway-group-toggle" :aria-expanded="expansion[group.id]"
        :aria-controls="'gateway-' + group.id" @click="expansion[group.id] = !expansion[group.id]">
        <PhCaretRight aria-hidden="true" /><span>{{ group.title }}<span class="gateway-group-count">（{{ group.routes.length + group.apps.length }}）</span></span>
      </button></h3>
      <div v-show="expansion[group.id]" :id="'gateway-' + group.id" class="table-wrap">
      <table class="table"><thead><tr><th>服务名称</th><th>网关路径</th><th>转发地址</th><th>接入类型</th><th class="gateway-actions-heading">操作</th></tr></thead>
        <tbody><tr v-for="route in group.routes" :key="route.id">
          <td class="rule-name">{{ route.name }}</td>
          <td><a class="gateway-link" :href="entry(route.path)" target="_blank" rel="noopener noreferrer">/proxy/{{ route.path }}/ <PhArrowSquareOut :size="14" aria-hidden="true" /></a></td>
          <td>{{ route.target }}</td><td>{{ accessLabels[routeType(route)] }}</td>
          <td><div class="table-actions gateway-actions">
            <label class="switch" :title="route.enabled ? '停用网关入口' : '启用网关入口'">
              <input type="checkbox" role="switch" :checked="route.enabled" :disabled="busy || saving"
                :aria-label="'启用 ' + route.name" @change="toggleEnabled(route, $event)" />
              <span aria-hidden="true"></span>
            </label>
            <button class="button ghost small" :disabled="busy || saving" @click="show(route)">编辑</button><button class="button danger-ghost small" :disabled="busy || saving" @click="remove(route)">删除</button></div></td>
        </tr>
        <tr v-for="item in group.apps" :key="item.app + ':' + item.entry">
          <td class="rule-name">{{ item.name }}</td>
          <td><a v-if="item.gateway_url" class="gateway-link" :href="item.gateway_url" target="_blank" rel="noopener noreferrer">{{ item.gateway_url }} <PhArrowSquareOut :size="14" aria-hidden="true" /></a><span v-else>/proxy/{{ item.path }}/</span></td>
          <td>{{ item.target || (item.gateway_url ? '—' : '端口待填写') }}</td>
          <td>{{ accessLabels[appType(item)] }}</td>
          <td><div v-if="!item.gateway_url" class="table-actions gateway-actions"><button class="button ghost small" :disabled="busy || saving" @click="useDiscovered(item)">{{ item.target ? '接入' : '填写端口' }}</button></div></td>
        </tr></tbody>
      </table>
    </div>
    </article>
  </template>
  <article v-if="!visibleRoutes.length && !discoveredApps.length" class="card">
    <div class="empty-state"><h3>{{ filtering ? "没有匹配的服务" : discovering ? "正在识别已安装应用…" : "还没有网关服务" }}</h3><p v-if="!filtering && !discovering">为可信的 HTTP 服务添加路径，通过飞牛域名统一访问。</p></div>
  </article>
  <Teleport to="body">
    <div v-if="open" class="modal-backdrop" @mousedown.self="close" @keydown.esc.stop="close">
    <section class="modal policy-modal" role="dialog" aria-modal="true" aria-labelledby="gateway-title">
      <header class="modal-header"><div><h2 id="gateway-title">{{ editing ? '编辑网关服务' : '添加网关服务' }}</h2></div>
        <div class="rule-header-actions"><button class="button ghost" :disabled="saving" @click="close">取消</button><button class="button primary" type="submit" form="gateway-form" :disabled="saving || probing">{{ saving ? '保存中…' : '保存' }}</button></div>
        <button class="icon-button modal-close" aria-label="关闭" :disabled="saving" @click="close">×</button>
      </header>
      <div class="modal-body"><div v-if="error" class="notice danger" role="alert">{{ error }}</div>
        <form id="gateway-form" class="form-grid modal-form-grid" @submit.prevent="save">
          <div class="field full"><label for="gateway-name">服务名称</label><input id="gateway-name" v-model.trim="form.name" class="input" required maxlength="80" placeholder="例如：音乐服务" /></div>
          <div class="field full"><label for="gateway-path">服务路径</label><input id="gateway-path" v-model.trim="form.path" class="input" required pattern="[a-z0-9][a-z0-9\-]{0,47}" title="使用小写字母、数字或连字符，以字母或数字开头" maxlength="48" placeholder="例如：music" /><small v-if="form.path" class="field-help gateway-preview">访问路径 · /app/nginx-web/proxy/{{ form.path }}/</small></div>
          <div class="field full"><label for="gateway-target">转发地址</label><input id="gateway-target" v-model.trim="form.target" @input="form.trust_first_certificate = false" class="input" type="url" required placeholder="http://127.0.0.1:4533" /><small class="field-help">填写可信设备的 HTTP 或 HTTPS 地址。</small></div>
          <div class="field full gateway-link-field">
            <span class="gateway-option-name">
              <label for="gateway-auto-fix-links">自动修正网页链接</label>
              <HelpHint label="查看自动修正网页链接的示例">
                首页能打开，图片或样式却加载失败时，可以开启。例如，网页引用的图片是 <code>/assets/logo.png</code>，开启后会从 <code>{{ exampleGatewayPath }}assets/logo.png</code> 加载。
              </HelpHint>
            </span>
            <div class="gateway-link-setting">
              <label class="switch">
                <input id="gateway-auto-fix-links" v-model="autoFixLinks" type="checkbox" role="switch" aria-describedby="gateway-auto-fix-help" />
                <span aria-hidden="true"></span>
              </label>
              <span v-if="advice" id="gateway-auto-fix-help" class="gateway-advice">{{ adviceLabel(advice.auto_fix_links) }}</span>
              <small v-else id="gateway-auto-fix-help">已在服务里配置网关访问地址时，可以关闭。</small>
            </div>
          </div>
          <details ref="advancedSettings" class="full gateway-advanced" :open="routeAdvancedOnOpen">
            <summary>高级设置</summary>
            <div class="gateway-option">
              <input id="gateway-base" :aria-describedby="advice ? 'gateway-base-advice' : undefined" v-model="form.use_gateway_base" type="checkbox" />
              <span class="gateway-option-name">
                <label for="gateway-base">使用网关路径作为网页基础路径</label>
                <HelpHint label="查看网页基础路径的示例">
                  让网页从网关入口计算相对地址。例如，在个人资料页点击相对链接 <code>login</code>，即使当前页面在多层目录下，也会打开 <code>{{ exampleGatewayPath }}login</code>。
                </HelpHint>
              </span>
              <span v-if="advice" id="gateway-base-advice" class="gateway-advice">{{ adviceLabel(advice.use_gateway_base) }}</span>
            </div>
            <div class="gateway-option">
              <input id="gateway-page-fallback" :aria-describedby="advice ? 'gateway-fallback-advice' : undefined" v-model="form.page_fallback" type="checkbox" />
              <span class="gateway-option-name">
                <label for="gateway-page-fallback">子页面返回 404 时回退到首页</label>
                <HelpHint label="查看子页面 404 回退的示例">
                  从首页点进设置页正常，刷新 <code>{{ exampleGatewayPath }}settings</code> 却提示 404 时，可以开启。网关会先返回应用首页，再由应用显示设置页。缺失的图片和接口仍会返回 404。
                </HelpHint>
              </span>
              <span v-if="advice" id="gateway-fallback-advice" class="gateway-advice">{{ adviceLabel(advice.page_fallback) }}</span>
            </div>
          </details>
          <div v-if="form.target.toLowerCase().startsWith('https://') && !form.tls_fingerprint" class="full gateway-first-trust">
            <input id="gateway-first-trust" v-model="form.trust_first_certificate" type="checkbox" />
            <label for="gateway-first-trust">首次访问时自动信任此设备的证书</label>
          </div>
          <div class="full gateway-diagnostics">
            <div class="gateway-probe-actions">
              <button type="button" class="button secondary" :disabled="probing || saving" :aria-busy="probing" @click="probe">{{ probing ? '检测中…' : '检测连接' }}</button>
              <button v-if="hasAdvice" type="button" class="button secondary" :disabled="!adviceDiffers || saving" @click="applyAdvice">{{ adviceDiffers ? '采用建议' : '已符合建议' }}</button>
              <span v-if="probeResult?.code === 'connected'" class="gateway-probe-summary" role="status">{{ probeResult.message }}{{ hasAdvice ? '' : ' · 暂无足够信息推荐设置' }}</span>
              <span v-if="form.tls_fingerprint" class="badge success">已指定信任证书</span><button v-if="form.tls_fingerprint" type="button" class="button ghost small" :disabled="saving || probing" @click="clearTrust">清除证书信任</button></div>
            <p v-if="probeResult && probeResult.code !== 'connected' && !probing" class="gateway-probe-status" role="status">{{ probeResult.message }}</p>
            <div v-if="form.tls_fingerprint" class="gateway-trust-summary"><span>信任指纹（SHA-256）</span><code>{{ form.tls_fingerprint }}</code><small>仅限此服务和当前目标地址，证书过期或更换后拒绝连接。</small></div>
            <section v-if="probeResult?.certificate" class="gateway-certificate" aria-label="目标证书">
              <dl><div><dt>证书名称</dt><dd>{{ probeResult.certificate.subject || '未提供' }}</dd></div><div><dt>颁发者</dt><dd>{{ probeResult.certificate.issuer || '未提供' }}</dd></div><div><dt>有效期</dt><dd>{{ certificateDate(probeResult.certificate.not_before) }} 至 {{ certificateDate(probeResult.certificate.not_after) }}</dd></div><div><dt>适用名称</dt><dd>{{ probeResult.certificate.names.join('、') || '未声明' }}</dd></div><div><dt>SHA-256 指纹</dt><dd><code>{{ probeResult.certificate.fingerprint }}</code></dd></div></dl>
              <button v-if="probeResult.can_trust && form.tls_fingerprint !== probeResult.certificate.fingerprint" type="button" class="button secondary" :disabled="saving || probing" @click="trustCertificate">信任此证书</button>
              <small v-if="probeResult.can_trust">信任前请核对该证书属于目标设备。保存后生效。</small>
            </section>
          </div>
          <div v-if="!editing" class="field full"><label><input v-model="form.enabled" type="checkbox" /> 启用此服务</label></div>
        </form>
      </div>
    </section>
  </div></Teleport>
</template>

<style scoped>
.gateway-option-name { display: inline-flex; align-items: center; gap: 4px; width: fit-content; max-width: 100%; }
.gateway-link-field > .gateway-option-name { min-height: var(--control-height); }
.gateway-link-field > .gateway-option-name label { color: var(--text); font-weight: 600; cursor: pointer; }
#gateway-form .gateway-link-field { grid-template-columns: minmax(132px, max-content) minmax(0, 1fr); }
.gateway-link-setting { align-self: center; display: flex; align-items: center; gap: 10px; }
.gateway-link-setting .switch { flex: none; cursor: pointer; }
.gateway-link-setting input:focus-visible + span { outline: 2px solid var(--accent); outline-offset: 2px; }
.gateway-link-setting small { color: var(--muted); }
.gateway-advanced summary { width: fit-content; cursor: pointer; color: var(--text); font-weight: 600; }
.gateway-option { display: flex; align-items: center; gap: 8px; margin-top: 10px; }
.gateway-option input { flex: none; width: 16px; height: 16px; min-height: 0; margin: 0; accent-color: var(--accent); }
.gateway-option label { width: fit-content; color: var(--text); cursor: pointer; font-weight: 600; }
.gateway-option input:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.gateway-advice, .gateway-probe-summary { color: var(--text-muted); font-size: 13px; }
.gateway-advice { white-space: nowrap; }
.gateway-first-trust { display: flex; align-items: center; gap: 8px; }
.gateway-first-trust input { margin: 0; }
.gateway-group + .gateway-group { margin-top: 10px; }
.gateway-group h3 { margin: 0; font-size: 13px; font-weight: 600; line-height: 20px; }
.gateway-group-count { font-size: 12px; font-weight: 400; color: var(--text-muted); }
.gateway-group-toggle { width: 100%; display: flex; align-items: center; gap: 8px; padding: 10px 12px; border: 0; background: transparent; color: inherit; font: inherit; cursor: pointer; }
.gateway-group-toggle[aria-expanded="true"] svg { transform: rotate(90deg); }
.gateway-intro { margin: 8px 0 12px; color: var(--text-muted); }
.gateway-intro span { margin-inline-start: .5em; }
.gateway-preview { overflow-wrap: anywhere; }
.gateway-actions-heading { width: 1%; }
.gateway-actions { align-items: center; justify-content: flex-start; gap: 8px; white-space: nowrap; }
.gateway-actions .switch { flex: none; cursor: pointer; }
.gateway-actions .switch:focus-within { outline: 2px solid var(--accent); outline-offset: 2px; border-radius: 20px; }
.gateway-link:any-link { color: LinkText; }
.gateway-type-filter { width: 150px; max-width: 100%; }
.gateway-search { width: min(100%, 300px); }
.gateway-probe-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.gateway-probe-status { margin: 8px 0; color: var(--text-muted); font-size: 13px; line-height: 1.4; }
.gateway-trust-summary, .gateway-certificate { border: 1px solid var(--line); border-radius: 9px; padding: 12px; margin-top: 8px; overflow-wrap: anywhere; }
.gateway-trust-summary { display: grid; gap: 6px; }
.gateway-certificate dl { margin: 0 0 10px; }
.gateway-certificate dl > div { display: grid; grid-template-columns: 110px minmax(0, 1fr); gap: 10px; padding: 5px 0; }
.gateway-certificate dt { color: var(--text-muted); }
.gateway-certificate dd { margin: 0; }
.gateway-certificate small { display: block; margin-top: 8px; }
code { overflow-wrap: anywhere; font-size: 12px; }
@media (max-width: 520px) {
  #gateway-form .gateway-link-field { display: grid; grid-template-columns: max-content 1fr; align-items: center; }
  .gateway-link-setting { display: contents; }
  .gateway-link-setting small { grid-column: 1 / -1; }
  #gateway-form .gateway-link-field:has(.gateway-advice) { grid-template-columns: max-content auto 1fr; }
  .gateway-option { flex-wrap: wrap; }
}
@media (max-width: 600px) { .gateway-certificate dl > div { grid-template-columns: 1fr; gap: 4px; } }
</style>
