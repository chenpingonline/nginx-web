<script setup lang="ts">
import NginxListInput from "./NginxListInput.vue";
import NginxQuantityInput from "./NginxQuantityInput.vue";
import { minListenPort, listenPortHelp } from "../permissionMode";
import RuleEditorTabs from "./RuleEditorTabs.vue";
import { useRuleEditorTabs } from "../composables/useRuleEditorTabs";
import ListenTypePicker from "./ListenTypePicker.vue";
import AppSelect from "./AppSelect.vue";
import { computed, nextTick, reactive, ref, watch, watchEffect } from "vue";
import { PhPlusCircle } from "@phosphor-icons/vue";
import type {
  CertificateMeta,
  RuleGroup,
  GroupField,
  ProxyRule,
  ProxyRuleInput,
  RateLimitPolicy,
  Settings,
  UpstreamPool,
} from "../types";
import { formatQuantity, requestBodySizeFields } from "../nginxQuantity";
import { formatDate } from "../utils";
import LocationSettingsEditor from "./LocationSettingsEditor.vue";
import AuthProfileManager from "./AuthProfileManager.vue";
import HelpHint from "./HelpHint.vue";
import type { SourceEntry } from "../nginxConfig";
import type { AuthProfile, LocationRule, LocationSettings } from "../types";
const props = defineProps<{
  rule: ProxyRule | null;
  groups: RuleGroup[];
  initialGroup: string;
  sourceEntry?: SourceEntry;
  settings: Settings;
  certificates: CertificateMeta[];
  upstreamPools: UpstreamPool[];
  rateLimitPolicies: RateLimitPolicy[];
  rateLimitsEnabled?: boolean;
  authProfiles: AuthProfile[];
  manageAuthProfiles?: boolean;
  busy: boolean;
  confirmAction: (title: string, message: string) => Promise<boolean>;
}>();
const emit = defineEmits<{
  save: [value: ProxyRuleInput, applyAfter: boolean];
  authProfilesChanged: [profiles: AuthProfile[]];
  manageRateLimits: [policy?: RateLimitPolicy];
}>();
const addRateLimitValue = "__add_rate_limit_policy__";
const addAuthProfileValue = "__add_auth_profile__";
const authProfileManager = ref<InstanceType<typeof AuthProfileManager>>();
const expandedLocations = reactive(new Set<string>());
const { activeTab, revealInvalid } = useRuleEditorTabs("basic", input => {
  const id = input.closest<HTMLElement>("[data-location-id]")?.dataset.locationId;
  if (id) expandedLocations.add(id);
});
const editorTabs = computed(() => [
  { id: "basic", label: "基本" },
  { id: "paths", label: "自定义路径", count: form.locations.length },
  { id: "security", label: "安全与限制" },
  { id: "proxy", label: "代理与超时" },
]);
const authError = ref("");
function defaultLocation(): LocationSettings {
  return {
    backend_type: "proxy", upstream_scheme: "http", upstream_pool_id: "", upstream_host: "127.0.0.1", upstream_port: 8080,
    static_path: __CONTAINER__ ? "/mnt/www" : __STANDALONE__ ? "/srv/www" : "/vol1/data/www", static_alias: false, index_files: ["index.html", "index.htm"], autoindex: false, expires: "", try_files: [],
    return_code: 302, return_target: "", redirect_to_https: false, rewrites: [],
    cache: { enabled: false, keys_zone_mb: 10, max_size_mb: 1024, inactive_minutes: 60, valid_seconds: 300, slice_kb: 0, use_stale: true, key: "$scheme$request_method$host$request_uri", bypass: [] },
    allow: [], deny: [], request_headers: [], response_headers: [], basic_auth: false, basic_auth_realm: "Restricted", basic_auth_file: "", auth_request: "",
    secure_link: { enabled: false, secret: "", argument: "md5" }, dav: { enabled: false, methods: ["PUT", "DELETE", "MKCOL", "COPY", "MOVE"], create_full_put_path: true, min_delete_depth: 0 },
    sub_filters: [], sub_filter_once: true, sub_filter_types: ["text/html"], addition_before: "", addition_after: "", mirror: "", mirror_request_body: false,
    ssi: false, valid_referers: [], deny_invalid_referer: false,
  };
}
const form = reactive<ProxyRuleInput>({
  name: "",
  enabled: true,
  listen_port: 9080,
  domains: [],
  tls: false,
  redirect_to_https: false,
  redirect_https_port: 443,
  http2: true,
  certificate_id: "",
  upstream_scheme: "http",
  upstream_host: "127.0.0.1",
  upstream_port: 8080,
  upstream_pool_id: "",
  rate_limit_policy_id: "",
  preserve_host: true,
  websocket: true,
  streaming: true,
  verify_upstream_tls: false,
  connect_timeout_seconds: 10,
  read_timeout_seconds: 3600,
  send_timeout_seconds: 3600,
  client_max_body_mb: 0,
  rate_limit: {
    enabled: false,
    requests_per_second: 20,
    burst: 40,
    no_delay: true,
    connections: 0,
    download_kbps: 0,
  },
  authentication: { enabled: false, mode: "basic", profile_id: "", forward_authorization: false },
  root_location: defaultLocation(),
  locations: [],
});
const bodySizeText = ref("0");
const customListenAddress = ref(false);
function toggleCustomListenAddress(event: Event) {
  customListenAddress.value = (event.target as HTMLInputElement).checked;
  if (!customListenAddress.value) {
    form.listen_ipv4 = undefined;
    form.listen_ipv6 = undefined;
  }
}
let initialSourceValues = "";
function sourceValues() { return JSON.stringify([form, bodySizeText.value]); }
defineExpose({ hasEdits: () => props.sourceEntry && sourceValues() !== initialSourceValues });
const unlimitedBodySize = computed(() => /^0+[kKmMgG]?$/.test(bodySizeText.value));
function updateBodySize(event: Event) {
  const input = event.target as HTMLInputElement;
  form.inherit_nginx_body_size = false;
  bodySizeText.value = input.value;
  try {
    Object.assign(form, requestBodySizeFields(input.value.trim()));
    input.setCustomValidity("");
  } catch (error) {
    input.setCustomValidity((error as Error).message);
  }
}
const activePaths = computed(() => [
  { ...form.root_location, upstream_scheme: form.upstream_scheme },
  ...form.locations.filter(location => location.enabled).map(location => location.settings),
]);
const hasHTTPProxy = computed(() => activePaths.value.some(path => path.backend_type === "proxy"));
const hasHTTPSProxy = computed(() => activePaths.value.some(path => path.backend_type === "proxy" && path.upstream_scheme === "https"));
const locationMatchOptions = {
  prefix: { label: "前缀", example: "/api/", help: "填写请求路径的开头，例如 /api/ 可匹配 /api/users。" },
  exact: { label: "精确", example: "/health", help: "填写完整的请求路径，例如 /health 只匹配 /health。" },
  priority_prefix: { label: "优先前缀 (^~)", example: "/images/", help: "填写请求路径的开头。当它是最长的匹配前缀时，跳过正则匹配。" },
  regex: { label: "正则 (~)", example: "^/api/", help: "填写区分大小写的正则表达式，例如 ^/api/ 匹配以 /api/ 开头的路径。" },
  regex_i: { label: "正则忽略大小写 (~*)", example: "^/api/", help: "填写忽略大小写的正则表达式，例如 ^/api/ 也能匹配 /API/users。" },
  named: { label: "命名路径 (@)", example: "@fallback", help: "填写以 @ 开头的名称，例如 @fallback，供 Nginx 内部跳转使用。" },
};
function locationSummary(settings: LocationSettings) {
  if (settings.backend_type === "access") return "访问控制";
  if (settings.backend_type === "static") return `静态文件 → ${settings.static_path || "未选择目录"}`;
  if (settings.backend_type === "return") return `返回 ${settings.return_code} → ${settings.return_target || "未填写内容"}`;
  if (settings.backend_type === "status") return "连接状态";
  const pool = props.upstreamPools.find(pool => pool.id === settings.upstream_pool_id);
  const target = settings.upstream_pool_id ? (pool?.name || "转发服务组") : `${settings.upstream_host}:${settings.upstream_port}`;
  return `${settings.backend_type === "proxy" ? "反向代理" : settings.backend_type.toUpperCase()} → ${target}${settings.backend_type === "proxy" ? settings.upstream_path ?? "" : ""}`;
}
const inheritanceOptions: { key: GroupField; label: string }[] = [
  { key: "listen_type", label: "监听类型" },
  { key: "tls", label: "入口协议" }, { key: "listen_port", label: "监听端口" },
  { key: "certificate_id", label: "证书" }, { key: "http2", label: "HTTP/2" },
];
const ruleGroup = computed({
  get: () => form.group_id || "",
  set: (id: string) => {
    form.group_id = id;
    if (!id) form.inherit_fields = [];
  },
});
const selectedGroup = computed(() => props.groups.find(g => g.id === form.group_id));
const hasExternalAuthentication = computed(() =>
  [form.root_location, ...form.locations.map(location => location.settings)]
    .some(settings => settings.basic_auth || Boolean(settings.auth_request?.trim())),
);
const selectedRateLimitPolicy = computed(() =>
  props.rateLimitPolicies.find(policy => policy.id === form.rate_limit_policy_id),
);
const rateLimitPolicySelection = computed({
  get: () => form.rate_limit_policy_id,
  set: (value: string) => {
    if (value === addRateLimitValue) {
      nextTick(() => emit("manageRateLimits"));
      return;
    }
    form.rate_limit_policy_id = value;
  },
});
const selectedAuthProfile = computed(() => props.authProfiles.find(profile => profile.id === form.authentication.profile_id));
const authProfileSelection = computed({
  get: () => form.authentication.profile_id,
  set: (value: string) => {
    if (value === addAuthProfileValue) {
      nextTick(() => authProfileManager.value?.show());
      return;
    }
    form.authentication.profile_id = value;
    authError.value = "";
  },
});
const inherits = (field: GroupField) => Boolean(selectedGroup.value && form.inherit_fields?.includes(field));
function syncInherited() {
  const group = selectedGroup.value;
  if (!group) return;
  if (inherits("listen_type")) form.listen_type = group.listen_type || "ipv4";
  if (inherits("tls")) form.tls = group.tls;
  if (inherits("listen_port")) form.listen_port = group.listen_port;
  if (inherits("certificate_id")) form.certificate_id = group.certificate_id;
  if (inherits("http2")) form.http2 = group.http2;
  if (!form.tls) form.certificate_id = "";
}
watch(() => [form.group_id, form.inherit_fields, props.groups], syncInherited, { deep: true });
watch(
  () => props.rule,
  (rule) => {
    expandedLocations.clear();
    Object.assign(
      form,
      { listen_type: "ipv4" },
      rule ?? {
        name: "",
        enabled: true,
        listen_port: props.settings.default_http_port,
        domains: [],
        tls: false,
        redirect_to_https: false,
        redirect_https_port: 443,
        http2: true,
        certificate_id: "",
        upstream_scheme: "http",
        upstream_host: "127.0.0.1",
        upstream_port: 8080,
        upstream_pool_id: "",
        rate_limit_policy_id: "",
        preserve_host: true,
        websocket: true,
        streaming: true,
        verify_upstream_tls: false,
        connect_timeout_seconds: 10,
        read_timeout_seconds: 3600,
        send_timeout_seconds: 3600,
        client_max_body_mb: 0,
        rate_limit: {
          enabled: false,
          requests_per_second: 20,
          burst: 40,
          no_delay: true,
          connections: 0,
          download_kbps: 0,
        },
        authentication: { enabled: false, mode: "basic", profile_id: "", forward_authorization: false },
        root_location: defaultLocation(),
        locations: [],
      },
    );
    form.listen_ipv4 = rule?.listen_ipv4;
    form.listen_ipv6 = rule?.listen_ipv6;
    customListenAddress.value = Boolean(
      (form.listen_ipv4 && form.listen_ipv4 !== "0.0.0.0") ||
      (form.listen_ipv6 && form.listen_ipv6 !== "::"),
    );
    form.comments = rule?.comments;
    form.inherit_nginx_body_size = rule?.inherit_nginx_body_size;
    form.client_max_body_size = rule?.client_max_body_size;
    bodySizeText.value = form.client_max_body_size ?? formatQuantity(form.client_max_body_mb, "mib");
    form.rate_limit = {
      enabled: false,
      requests_per_second: 20,
      burst: 40,
      no_delay: true,
      connections: 0,
      download_kbps: 0,
      ...rule?.rate_limit,
    };
    form.authentication = {
      enabled: false,
      mode: "basic",
      profile_id: "",
      forward_authorization: false,
      ...rule?.authentication,
    };
    form.redirect_to_https = rule?.redirect_to_https ?? rule?.root_location?.redirect_to_https ?? false;
    form.redirect_https_port = rule?.redirect_https_port || 443;
    form.root_location = rule?.root_location
      ? JSON.parse(JSON.stringify(rule.root_location))
      : defaultLocation();
    if (rule?.root_location && ["proxy","grpc","fastcgi","uwsgi","scgi","memcached"].includes(rule.root_location.backend_type)) {
      form.upstream_pool_id = rule.root_location.upstream_pool_id || "";
      form.upstream_scheme = rule.root_location.upstream_scheme;
      form.upstream_host = rule.root_location.upstream_host || rule.upstream_host;
      form.upstream_port = rule.root_location.upstream_port || rule.upstream_port;
    }
    form.root_location.redirect_to_https = false;
    form.locations = rule?.locations
      ? JSON.parse(JSON.stringify(rule.locations))
      : [];
    for (const location of form.locations) {
      if (location.name && location.name !== location.path) location.custom_note = true;
    }
    form.group_id = rule?.group_id ?? (rule ? "" : props.initialGroup);
    form.inherit_fields = rule ? [...(rule.inherit_fields ?? [])] : form.group_id ? inheritanceOptions.map(o => o.key) : [];
    syncInherited();
    form.domains = [...(rule?.domains ?? [])];
    if (props.sourceEntry) initialSourceValues = sourceValues();
  },
  { immediate: true },
);
watchEffect(() => {
  for (const location of form.locations) {
    if (!location.custom_note) location.name = location.path;
  }
});
watch(() => form.tls, (tls) => {
  if (tls) form.redirect_to_https = false;
});
function changeTLS() {
  if (
    !inherits("listen_port") && (!props.rule ||
    [
      props.settings.default_http_port,
      props.settings.default_https_port,
    ].includes(form.listen_port))
  )
    form.listen_port = form.tls
      ? props.settings.default_https_port
      : props.settings.default_http_port;
  syncInherited();
  if (!form.tls) form.certificate_id = "";
}
function parseBackendAddress(value: string) {
  const raw = value.trim();
  const hasScheme = /^https?:\/\//i.test(raw);
  // Leave plain hosts and unbracketed IPv6 unchanged.
  const address = raw.replace(/^https?:\/\//i, "");
  const slash = address.indexOf("/");
  const upstreamPath = slash < 0 ? "" : address.slice(slash);
  const authority = slash < 0 ? address : address.slice(0, slash);
  if (!hasScheme && !/^(?:\[[^\]]+\]|[^:/\s]+):\d+$/.test(authority)) return null;
  if (/[?#\\\s]/.test(raw) || (upstreamPath && !/^\/[a-zA-Z0-9/._~+-]*$/.test(upstreamPath))) return null;
  if (form.root_location.backend_type !== "proxy" && upstreamPath && upstreamPath !== "/") return null;
  try {
    const url = new URL(hasScheme ? raw : `${form.upstream_scheme}://${raw}`);
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) return null;
    const port = Number(url.port || (url.protocol === 'https:' ? 443 : 80));
    if (!url.hostname || port < 1 || port > 65535) return null;
    return { upstreamPath, upstream_host: url.hostname.replace(/^\[|\]$/g, ''), upstream_port: port, upstream_scheme: url.protocol === 'https:' ? 'https' as const : 'http' as const };
  } catch { return null; }
}
function applyBackendAddress(parsed: NonNullable<ReturnType<typeof parseBackendAddress>>) {
  const { upstreamPath, ...endpoint } = parsed;
  Object.assign(form, endpoint);
  if (form.root_location.backend_type === 'proxy') form.root_location.upstream_path = upstreamPath;
}
function normalizeBackendAddress() {
  const parsed = parseBackendAddress(form.upstream_host);
  if (parsed) applyBackendAddress(parsed);
}
function pasteBackendAddress(event: ClipboardEvent) {
  const raw = event.clipboardData?.getData('text') || '';
  const parsed = parseBackendAddress(raw);
  if (!parsed) return;
  event.preventDefault();
  applyBackendAddress(parsed);
}
function submit(event: SubmitEvent) {
  if (form.authentication.enabled && !form.authentication.profile_id) {
    activeTab.value = "security";
    authError.value = "启用认证时必须选择认证策略。";
    return;
  }
  authError.value = "";
  form.root_location.redirect_to_https = false;
  if (!form.upstream_pool_id) normalizeBackendAddress();
  Object.assign(form.root_location, {
    upstream_scheme: form.upstream_scheme,
    upstream_pool_id: form.upstream_pool_id,
    upstream_host: form.upstream_host,
    upstream_port: form.upstream_port,
  });
  emit(
    "save",
    { ...form },
    event.submitter?.getAttribute("value") !== "draft",
  );
}
function createLocationID() {
  if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
    const bytes = crypto.getRandomValues(new Uint8Array(10));
    return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
  }
  return `${Date.now().toString(16)}${Math.random().toString(16).slice(2)}`
    .replaceAll(".", "")
    .slice(0, 20)
    .padEnd(20, "0");
}
function restoreEmptyNote(location: LocationRule) {
  if (!location.name) delete location.custom_note;
}
function toggleLocation(id: string) {
  if (expandedLocations.has(id)) expandedLocations.delete(id);
  else expandedLocations.add(id);
}
async function removeLocation(location: LocationRule) {
  const target = location.path.trim() ? `“${location.path}”（${locationMatchOptions[location.match].label}）` : "这条尚未填写匹配路径的规则";
  if (!await props.confirmAction("删除自定义路径", `确定删除${target}及其设置吗？保存并应用后生效。`)) return;
  const index = form.locations.indexOf(location);
  if (index < 0) return;
  form.locations.splice(index, 1);
  expandedLocations.delete(location.id);
  const next = form.locations[index] ?? form.locations[index - 1];
  await nextTick();
  document.getElementById(next ? `location-toggle-${next.id}` : "add-location")?.focus();
}
async function addLocation() {
  const id = createLocationID();
  form.locations.unshift({
    id,
    name: "",
    enabled: true,
    path: "/api/",
    match: "prefix",
    settings: defaultLocation(),
  });
  expandedLocations.add(id);
  await nextTick();
  const card = document.getElementById(`location-${id}`);
  card?.closest(".rule-tab-panel")?.scrollTo({ top: 0, behavior: "smooth" });
}
</script>
<template>
  <form id="proxy-rule-form" class="form-grid modal-form-grid rule-form-grid tabbed-rule-form" @submit.prevent="submit" @invalid.capture="revealInvalid">
    <RuleEditorTabs v-model="activeTab" prefix="http" :tabs="editorTabs" />
    <div v-show="activeTab === 'basic'" id="http-panel-basic" class="rule-tab-panel form-grid rule-form-grid" role="tabpanel" aria-labelledby="http-tab-basic" data-editor-tab="basic">
    <div class="rule-basics-row">
      <div class="field">
        <label for="rule-name">名称</label>
        <output v-if="sourceEntry" id="rule-name">{{ sourceEntry.file.name }}</output>
        <input v-else id="rule-name" v-model.trim="form.name" class="input" required maxlength="80" autofocus />
      </div>
      <div class="field rule-group-field">
        <label for="rule-group">所属分组</label>
        <output v-if="sourceEntry" id="rule-group">自定义配置</output>
        <div v-else class="rule-group-controls">
          <AppSelect id="rule-group" v-model="ruleGroup" class="select">
            <option value="">未分组</option>
            <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option>
          </AppSelect>
          <div class="checkbox-row rule-enabled" title="启用或停用此规则">
            <input id="rule-enabled" v-model="form.enabled" type="checkbox" aria-label="启用此规则" />
            <label for="rule-enabled">启用</label>
          </div>
        </div>
      </div>
    </div>
      <div v-if="selectedGroup" class="field-help group-inheritance full">
        <span>继承分组设置（取消勾选可自定义）：</span>
        <label v-for="option in inheritanceOptions" :key="option.key" class="checkbox-row"><input v-model="form.inherit_fields" type="checkbox" :value="option.key" />{{ option.label }}</label>
      </div>
    <div class="form-section">
      <span>监听设置</span><small>定义访问域名、监听端口与协议</small>
    </div>
    <section class="rule-settings-panel" aria-label="监听设置">
    <div class="field full section-content">
      <label class="field-label-with-help">监听类型<HelpHint text="IPv6 入口可以转发到 IPv4 后端；需放行对应端口。" /></label>
      <div class="listen-controls">
        <ListenTypePicker v-model="form.listen_type" :disabled="inherits('listen_type')" />
        <div v-if="sourceEntry" class="checkbox-row">
          <input id="custom-listen-address" type="checkbox" :checked="customListenAddress" @change="toggleCustomListenAddress" />
          <label for="custom-listen-address">自定义监听地址</label>
        </div>
      </div>
    </div>
    <template v-if="sourceEntry && customListenAddress">
      <div v-if="form.listen_type !== 'ipv6'" class="field section-content listen-address-field">
        <label for="source-ipv4">IPv4 监听地址</label>
        <input id="source-ipv4" v-model.trim="form.listen_ipv4" class="input" placeholder="0.0.0.0" />
      </div>
      <div v-if="form.listen_type !== 'ipv4'" class="field section-content listen-address-field">
        <label for="source-ipv6">IPv6 监听地址</label>
        <input id="source-ipv6" v-model.trim="form.listen_ipv6" class="input" placeholder="::" />
      </div>
    </template>
    <div v-if="form.default_type" class="field section-content"><label for="source-default-type">默认内容类型</label><input id="source-default-type" v-model="form.default_type" class="input" /></div>
    <div class="field full section-content entry-domain-field">
      <label for="rule-domains">域名 / IP</label
      ><NginxListInput
        id="rule-domains"
        v-model="form.domains" directive="server_name" multiline
        class="textarea"
        required
        placeholder="www.example.com example.com（* 表示默认站点）"
      />
    </div>
    <div class="field section-content section-left">
      <label for="listen-port" class="field-label-with-help">监听端口<HelpHint :text="listenPortHelp" /></label
      ><input
        :disabled="inherits('listen_port')"
        id="listen-port"
        v-model.number="form.listen_port"
        class="input"
        type="number"
        :min="minListenPort"
        max="65535"
        required
      />
    </div>
    <div class="field section-content section-right">
      <label>入口协议</label
      ><label class="checkbox-row"
        ><input v-model="form.tls" :disabled="inherits('tls')" type="checkbox" @change="changeTLS" /> 启用
        HTTPS</label
      >
    </div>
    <div v-if="!form.tls" class="field full section-content redirect-https-field">
      <label class="field-label-with-help">自动跳转<HelpHint text="使用 308 保留请求路径；需另有相同域名的 HTTPS 规则监听目标端口。" /></label>
      <div class="redirect-https-controls">
        <label class="checkbox-row"><input v-model="form.redirect_to_https" type="checkbox" />HTTP 自动跳转 HTTPS</label>
        <label v-if="form.redirect_to_https" class="redirect-port-control" for="redirect-https-port">
          <span>目标端口</span>
          <input id="redirect-https-port" v-model.number="form.redirect_https_port" class="input" type="number" min="1" max="65535" required />
        </label>
      </div>

    </div>
    <div v-if="form.tls" class="field section-content">
      <label class="field-label-with-help">证书<HelpHint text="没有证书时，请先到“SSL/TLS 证书”页面导入。" /></label
      ><AppSelect
        :disabled="inherits('certificate_id')"
        id="certificate"
        v-model="form.certificate_id"
        class="select"
        aria-label="SSL/TLS 证书"
        required
      >
        <option value="">请选择证书</option>
        <option v-for="cert in certificates" :key="cert.id" :value="cert.id">
          {{ cert.name }} · {{ formatDate(cert.not_after, true) }}
        </option></AppSelect
      >
    </div>
    <div v-if="!form.tls && sourceEntry" class="field section-content section-right"><label for="source-h2c">明文 HTTP/2</label><input id="source-h2c" v-model="form.cleartext_http2" type="checkbox" /></div>
    <div v-if="form.tls" class="field section-content section-right">
      <label>HTTP/2</label
      ><label class="checkbox-row"
        ><input v-model="form.http2" :disabled="inherits('http2')" type="checkbox" /> 启用 HTTP/2</label
      >
    </div>
    </section>
    <div class="form-section">
      <span>默认路径 /</span><small>未匹配自定义路径的请求在这里处理</small>
    </div>
    <section class="rule-settings-panel" aria-label="默认路径">
      <div class="full section-content">
        <LocationSettingsEditor :model="form.root_location" :upstream-pools="upstreamPools" :rule-auth-enabled="form.authentication.enabled" root>
          <template #upstream>
    <div class="target-service-fields full section-content">
      <div class="field target-pool-field">
        <label class="field-label-with-help">服务组<HelpHint text="转发服务组支持权重、备份节点、故障恢复和负载均衡。" /></label
        ><AppSelect
          id="upstream-pool"
          v-model="form.upstream_pool_id"
          class="select"
          aria-label="转发服务组"
        >
          <option value="">单节点服务</option>
          <option
            v-for="pool in upstreamPools.filter(
              (item) => item.protocol === 'http',
            )"
            :key="pool.id"
            :value="pool.id"
          >
            {{ pool.name }} · {{ pool.servers.length }} 个节点
          </option></AppSelect
        >
      </div>
      <div v-if="['proxy', 'grpc'].includes(form.root_location.backend_type)" class="field">
        <label>后端协议</label
        ><AppSelect
          id="upstream-scheme"
          v-model="form.upstream_scheme"
          class="select"
          aria-label="转发服务协议"
        >
          <option value="http">HTTP</option>
          <option value="https">HTTPS</option>
        </AppSelect>
      </div>
      <div v-if="!form.upstream_pool_id" class="field target-host-field">
        <label for="upstream-host" class="field-label-with-help">目标主机<HelpHint text="粘贴完整地址可自动填写协议和端口。" /></label
        ><input
          id="upstream-host"
          @paste="pasteBackendAddress"
          @blur="normalizeBackendAddress"
          v-model.trim="form.upstream_host"
          class="input"
          required
          placeholder="IP、域名或 http://192.168.1.22:2330"
        />
      </div>
      <div v-if="!form.upstream_pool_id" class="field">
        <label for="upstream-port">目标端口</label
        ><input
          id="upstream-port"
          v-model.number="form.upstream_port"
          class="input"
          type="number"
          min="1"
          max="65535"
          required
        />
      </div>
    </div>
          </template>
        </LocationSettingsEditor>
      </div>
    </section>
    </div>
    <div v-show="activeTab === 'paths'" id="http-panel-paths" class="rule-tab-panel form-grid rule-form-grid" role="tabpanel" aria-labelledby="http-tab-paths" data-editor-tab="paths">
    <div class="form-section section-actions">
      <span>自定义路径</span><small>例如 /api/ 转发 Java，其他请求使用默认路径</small
      ><button id="add-location" type="button" class="button compact add-location-button" @click="addLocation">
        <PhPlusCircle :size="15" aria-hidden="true" />添加路径
      </button>
    </div>
    <section class="rule-settings-panel" aria-label="自定义路径">
    <div
      v-if="form.locations.length === 0"
      class="empty-inline full section-content"
    >尚未添加自定义路径，所有请求使用默认路径 /。</div>
    <div v-for="location in form.locations" :id="`location-${location.id}`" :key="location.id"
      :data-location-id="location.id" class="location-card full section-content" role="group" :aria-labelledby="`location-title-${location.id}`">
      <div class="location-card-header">
        <button :id="`location-toggle-${location.id}`" type="button" class="path-summary" :aria-expanded="expandedLocations.has(location.id)"
          :aria-controls="`location-body-${location.id}`" @click="toggleLocation(location.id)">
          <span class="path-summary-text">
            <strong :id="`location-title-${location.id}`">{{ location.path || "未填写路径" }}</strong>
            <span>{{ locationSummary(location.settings) }}</span>
          </span>
        </button>
        <div class="location-head-actions">
          <div class="checkbox-row">
            <input :id="`location-enabled-${location.id}`" v-model="location.enabled" type="checkbox" />
            <label :for="`location-enabled-${location.id}`">启用</label>
          </div>
          <button type="button" class="button danger compact" @click="removeLocation(location)">删除</button>
        </div>
      </div>
      <div :id="`location-body-${location.id}`" v-show="expandedLocations.has(location.id)" class="location-card-body">
        <div class="location-head">
          <div class="location-head-field">
            <label :for="`location-match-${location.id}`">匹配方式</label>
            <AppSelect :id="`location-match-${location.id}`" v-model="location.match" class="select"
              :aria-description="locationMatchOptions[location.match].help"
              @update:model-value="value => { if (['regex', 'regex_i', 'named'].includes(String(value))) location.settings.upstream_path = ''; }">
              <option v-for="(option, value) in locationMatchOptions" :key="value" :value="value">{{ option.label }}</option>
            </AppSelect>
          </div>
          <div class="location-head-field">
            <label :for="`location-path-${location.id}`">匹配路径</label>
            <input :id="`location-path-${location.id}`" v-model="location.path" class="input"
              :placeholder="locationMatchOptions[location.match].example" :aria-description="locationMatchOptions[location.match].help" required />
          </div>
          <div class="location-head-field">
            <label :for="`location-name-${location.id}`">备注</label>
            <input :id="`location-name-${location.id}`" v-model.trim="location.name" class="input" :placeholder="location.path"
              aria-description="备注默认跟随匹配路径，清空可恢复默认。" maxlength="80"
              @input="location.custom_note = true" @blur="restoreEmptyNote(location)" />
          </div>
        </div>
        <LocationSettingsEditor :model="location.settings" :regex="['regex', 'regex_i', 'named'].includes(location.match)"
          :directory-prefix="['prefix', 'priority_prefix'].includes(location.match) && location.path.endsWith('/')"
          :upstream-pools="upstreamPools" :rule-auth-enabled="form.authentication.enabled" />
      </div>
    </div>
    </section>
    </div>
    <div v-show="activeTab === 'security'" id="http-panel-security" class="rule-tab-panel form-grid rule-form-grid" role="tabpanel" aria-labelledby="http-tab-security" data-editor-tab="security">
    <div class="form-section"><span>规则公共设置</span><small>默认路径与自定义路径共用</small></div>
    <section class="rule-settings-panel" aria-label="规则公共设置">
    <div class="field section-content section-right body-limit-field">
      <label for="body-limit">请求体</label
      ><div class="body-limit-control"><input
        id="body-limit"
        :value="bodySizeText" @input="updateBodySize" required
        placeholder="512k"
        class="input"
        :class="{ 'has-unlimited-hint': unlimitedBodySize }"
        aria-description="0 表示不限制"
      /><span v-if="unlimitedBodySize" class="body-limit-hint" aria-hidden="true">0 表示不限制</span></div>
    </div>
      <div class="settings-subheading full">访问认证</div>

      <div class="field section-content section-left">
        <label>访问认证</label>
        <label class="checkbox-row"><input v-model="form.authentication.enabled" type="checkbox" :disabled="hasExternalAuthentication && !form.authentication.enabled" />启用用户名密码认证</label>
        <span v-if="hasExternalAuthentication && !form.authentication.enabled" class="field-help auth-mode-warning">根路径或自定义 Location 已配置外部认证，请先清除后再启用。</span>
      </div>
      <div class="field section-content section-right">
        <label class="field-label-with-help">认证策略</label>
        <div class="auth-policy-controls">
          <AppSelect id="auth-profile" v-model="authProfileSelection" class="select" aria-label="认证策略" :disabled="busy">
            <option value="">请选择认证策略</option>
            <option v-for="profile in authProfiles" :key="profile.id" :value="profile.id">{{ profile.name }} · {{ profile.users.filter(user => user.enabled).length }} 个用户</option>
            <option v-if="manageAuthProfiles !== false" :value="addAuthProfileValue" data-action>＋ 添加认证策略</option>
          </AppSelect>
          <button v-if="manageAuthProfiles !== false && selectedAuthProfile" type="button" class="button ghost compact policy-edit" :disabled="busy" @click="authProfileManager?.show(selectedAuthProfile)">编辑策略</button>
          <AuthProfileManager ref="authProfileManager" :profiles="authProfiles" :disabled="busy" hide-trigger @changed="emit('authProfilesChanged', $event)" />
        </div>

        <span v-if="authError" class="field-help auth-error">{{ authError }}</span>
      </div>
      <div v-if="form.authentication.enabled" class="auth-forward-row full section-content">
        <label class="checkbox-row"><input v-model="form.authentication.forward_authorization" type="checkbox" /><span>将 Authorization 请求头继续转发给后端</span></label>
        <span class="field-help">默认不转发，避免代理认证密码泄露给后端。仅在后端明确需要该请求头时开启。</span>
      </div>
    </section>
    </div>
    <div v-show="activeTab === 'proxy'" id="http-panel-proxy" class="rule-tab-panel form-grid rule-form-grid" role="tabpanel" aria-labelledby="http-tab-proxy" data-editor-tab="proxy">
    <div v-if="hasHTTPProxy" class="form-section"><span>反向代理设置</span><small>适用于本规则中使用 HTTP 反向代理的路径（含 HTTPS 后端）</small></div>
    <section v-if="hasHTTPProxy" class="rule-settings-panel" aria-label="反向代理设置">
    <div class="field section-content section-left">
      <label>Host 请求头</label
      ><label class="checkbox-row"
        ><input v-model="form.preserve_host" type="checkbox" /> 保留客户端
        Host</label
      >
    </div>
    <div class="field section-content section-right">
      <label>WebSocket</label
      ><label class="checkbox-row"
        ><input v-model="form.websocket" type="checkbox" />
        启用 WebSocket 支持</label
      >
    </div>
    <div class="field section-content section-left">
      <label>流式传输</label
      ><label class="checkbox-row"
        ><input v-model="form.streaming" type="checkbox" /> 关闭请求与响应缓冲</label
      >
    </div>
    <div
      v-if="hasHTTPSProxy"
      class="field section-content section-left"
    >
      <label>证书校验</label
      ><label class="checkbox-row"
        ><input v-model="form.verify_upstream_tls" type="checkbox" /> 校验转发服务
        SSL/TLS 证书</label
      >
    </div>
      <div class="settings-subheading full">后端超时</div>

    <div class="field section-content section-left">
      <label class="field-label-with-help">连接超时<HelpHint text="与后端服务器建立连接的等待时间。" /></label
      ><NginxQuantityInput unit="seconds"
        v-model="form.connect_timeout_seconds"
        class="input"
        min="1"
        max="600"
      />
    </div>
    <div class="field section-content section-right">
      <label class="field-label-with-help">读取超时<HelpHint text="从后端读取响应时，相邻两次读取之间的最长等待时间，不是整个请求的总耗时。" /></label
      ><NginxQuantityInput unit="seconds"
        v-model="form.read_timeout_seconds"
        class="input"
        min="1"
        max="86400"
      />
    </div>
    <div class="field section-content section-left">
      <label class="field-label-with-help">发送超时<HelpHint text="向后端发送请求时，相邻两次写入之间的最长等待时间，不是整个请求的总耗时。" /></label
      ><NginxQuantityInput unit="seconds"
        v-model="form.send_timeout_seconds"
        class="input"
        min="1"
        max="86400"
      />
    </div>
      <div v-if="rateLimitsEnabled !== false" class="settings-subheading full">访问限流</div>

    <div v-if="rateLimitsEnabled !== false" class="field full section-content entry-domain-field">
      <label class="field-label-with-help">限流策略<HelpHint text="同一规则下的 HTTP 反向代理路径共享按客户端 IP 统计的请求与连接额度；不同规则独立计数。静态文件路径不受此策略控制。" /></label
      ><div class="rate-limit-policy-controls">
        <AppSelect
          id="rate-limit-policy"
          v-model="rateLimitPolicySelection"
          class="select"
          aria-label="限流策略"
        >
          <option value="">不启用限流</option>
          <option
            v-for="policy in rateLimitPolicies"
            :key="policy.id"
            :value="policy.id"
          >
            {{ policy.name }} · {{ policy.settings.requests_per_second }} 请求/秒
          </option>
          <option :value="addRateLimitValue" data-action>＋ 添加限流策略</option>
        </AppSelect>
        <button v-if="selectedRateLimitPolicy" type="button" class="button ghost compact policy-edit" :disabled="busy" @click="emit('manageRateLimits', selectedRateLimitPolicy)">编辑策略</button>
      </div>
    </div>
    </section>
    <p v-if="!hasHTTPProxy" class="field-help full">当前规则没有 HTTP 反向代理路径，无需配置代理与超时。</p>
    </div>
  </form>
</template>

<style scoped>
#rule-domains { max-width: none; }
.listen-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 4px 24px; }
.listen-address-field > label { justify-content: flex-end; }
@media (max-width: 760px) {
  .rule-modal #proxy-rule-form .rule-settings-panel > .field.listen-address-field {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    align-items: center;
    column-gap: 8px;
  }
}

.target-service-fields { column-gap: 28px; }
.rule-modal .rule-form-grid .rule-settings-panel[aria-label="反向代理设置"] > .field .input { width: 100%; }
.settings-subheading { border-top: 1px solid var(--line); padding-top: 12px; margin-top: 4px; font-size: 13px; font-weight: 600; color: var(--text-muted); }
.rule-modal .rule-form-grid .rule-settings-panel[aria-label="反向代理设置"] > .field:not(.standalone-field) { grid-template-columns: 104px minmax(0, 1fr); }
.body-limit-control { position: relative; width: 100%; min-width: 0; }
.rule-modal .rule-form-grid .body-limit-control .input { width: 100%; }
.rule-modal .rule-form-grid .body-limit-control .input.has-unlimited-hint { padding-right: 105px; }
.body-limit-hint { position: absolute; right: 10px; top: 50%; transform: translateY(-50%); color: var(--text-muted); font-size: 12px; pointer-events: none; }
.location-card-header { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; column-gap: 12px; }
.location-card-body { padding-top: 8px; }
.path-summary { display: grid; grid-template-columns: auto minmax(0, 1fr); align-items: center; gap: 10px; min-width: 0; min-height: 30px; padding: 3px 4px; border: 0; border-radius: 5px; background: transparent; color: var(--text); text-align: left; overflow-wrap: anywhere; }
.path-summary-text { display: flex; flex-wrap: wrap; align-items: baseline; gap: 2px 10px; }
.path-summary::before { content: ""; width: 6px; height: 6px; flex: none; border: solid var(--text-muted); border-width: 0 1.5px 1.5px 0; transform: rotate(-45deg); }
.path-summary[aria-expanded="true"]::before { transform: rotate(45deg); }
.path-summary:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
.path-summary strong { color: var(--accent); }
.path-summary-text > span { color: var(--text-muted); font-size: 13px; font-weight: 600; }
.rule-group-controls { display: flex; align-items: center; gap: 12px; min-width: 0; }
.rule-enabled { flex: none; white-space: nowrap; }
.rule-enabled input { margin: 0; }
.field-label-with-help { gap: 6px; width: fit-content; }
#proxy-rule-form .rule-basics-row { grid-column: 1 / -1; width: min(100%, 780px); justify-self: center; display: grid; grid-template-columns: minmax(0, 372px) minmax(0, 1fr); justify-content: start; align-items: center; gap: 8px 36px; }
#proxy-rule-form .rule-basics-row > .field { display: grid; grid-template-columns: 104px minmax(0, 1fr); column-gap: 8px; align-items: center; }
#proxy-rule-form .rule-basics-row > .field > label { justify-content: flex-end; color: var(--text); font-weight: 600; }
#proxy-rule-form .rule-basics-row > .rule-group-field { grid-template-columns: max-content minmax(0, 1fr); }
#proxy-rule-form #rule-group { flex: 0 1 210px; min-width: 0; }
.rule-basics-row output { min-width: 0; overflow-wrap: anywhere; color: var(--text); }
@media (max-width: 760px) {
  #proxy-rule-form .rule-basics-row { grid-template-columns: minmax(0, 1fr); }
  #proxy-rule-form .rule-basics-row > .field, #proxy-rule-form .rule-basics-row > .rule-group-field { grid-template-columns: 5em minmax(0, 260px); }
}

.rule-settings-panel {
  grid-column: 1 / -1;
  min-width: 0;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 48px;
  padding: 16px 24px;
  border: 1px solid color-mix(in srgb, var(--text) 24%, var(--line));
  border-radius: 12px;
  background: color-mix(in srgb, var(--surface-soft) 55%, var(--surface));
}
.rule-settings-panel > .field:not(.standalone-field) > label:first-child { min-height: 34px; font-size: 15px; font-weight: 620; }
@media (max-width: 760px) {
  .rule-settings-panel { grid-template-columns: minmax(0, 1fr); gap: 14px; padding: 16px 12px; }
}

.group-inheritance { width: min(100%, 860px); justify-self: center; padding-left: 12px; display: flex; align-items: center; flex-wrap: wrap; gap: 10px 16px; }
.group-inheritance .checkbox-row { font-size: 14px; font-weight: 400; }
#proxy-rule-form .body-limit-field { grid-template-columns: max-content minmax(0, 1fr); }
.body-limit-field > label:first-child { white-space: nowrap; }
#http-panel-paths { grid-auto-rows: max-content; }
#http-panel-paths > .section-actions { padding-block: 5px; }
.add-location-button {
  min-height: 34px;
  padding-inline: 12px;
  border-color: color-mix(in srgb, var(--accent) 34%, var(--line));
  background: var(--accent-soft);
  color: var(--accent-dark);
  box-shadow: none;
}

.add-location-button:hover:not(:disabled) {
  border-color: color-mix(in srgb, var(--accent) 52%, var(--line));
  background: color-mix(in srgb, var(--accent) 14%, var(--surface));
}
.redirect-https-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 10px 24px; min-height: 34px; }
.redirect-port-control { display: flex; align-items: center; gap: 9px; color: var(--text-muted); font-size: 13px; }
#proxy-rule-form .redirect-port-control .input { width: 110px; }
.rate-limit-policy-controls { width: 33.333%; min-width: 220px; display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; align-items: center; }
.policy-edit { justify-self: start; }
.auth-policy-controls { min-width: 0; display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; align-items: center; }
.auth-forward-row { display: grid; gap: 5px; padding: 12px 14px; border: 1px solid var(--line); border-radius: 9px; background: color-mix(in srgb, var(--surface-soft) 70%, var(--surface)); }
.auth-forward-row .checkbox-row { min-height: auto; font-weight: 620; }
.auth-forward-row .field-help { padding-left: 25px; }
.auth-mode-warning { color: var(--warning); }
.auth-error { color: var(--danger); }
@media (max-width: 760px) {
  .rate-limit-policy-controls { width: 100%; min-width: 0; }
  .rate-limit-policy-controls,
  .auth-policy-controls { grid-template-columns: minmax(0, 1fr); }
  .auth-forward-row .field-help { padding-left: 0; }
}
</style>
