<script setup lang="ts">
import NginxQuantityInput from "./NginxQuantityInput.vue";
import { computed, onBeforeUnmount, ref, useId, watch } from "vue";
import { TrimApp } from "@trimjs/web-app";
import AppSelect from "./AppSelect.vue";
import NginxListInput from "./NginxListInput.vue";
import HelpHint from "./HelpHint.vue";
import { validStaticErrorPagePath } from "../nginxConfig";
import type { LocationSettings, UpstreamPool } from "../types";
const standalone = __STANDALONE__;
const container = __CONTAINER__;
const exampleRoot = container ? "/mnt/www" : standalone ? "/srv/www" : "/vol1/data/www";

const props = defineProps<{
  model: LocationSettings;
  upstreamPools: UpstreamPool[];
  root?: boolean;
  regex?: boolean;
  directoryPrefix?: boolean;
  ruleAuthEnabled?: boolean;
}>();

const bufferingFields = [
  {key: "proxy_buffering", label: "响应缓冲"},
  {key: "proxy_request_buffering", label: "请求缓冲"},
] as const;
const timeoutFields = [
  {key:"connect_timeout_seconds", label:"连接超时", max:600},
  {key:"read_timeout_seconds", label:"读取超时", max:86400},
  {key:"send_timeout_seconds", label:"发送超时", max:86400},
] as const;
const timeoutId = useId();
const customTimeout = ref(timeoutFields.some(({key}) => Boolean(props.model[key])));
function toggleTimeout(event: Event) {
  customTimeout.value = (event.target as HTMLInputElement).checked;
  if (!customTimeout.value) for (const {key} of timeoutFields) delete props.model[key];
}
const tryFilesId = useId();
const addRewrite = () => props.model.rewrites.push({ pattern: "^/(.*)$", replacement: "/$1", flag: "last" });
const addHeader = (kind: "request_headers" | "response_headers") =>
  props.model[kind].push({ name: "", value: "", always: kind === "response_headers" });
const changeBackend = () => { if (props.model.backend_type !== "static") props.model.dav.enabled = false; if (!["fastcgi","uwsgi","scgi"].includes(props.model.backend_type)) delete props.model.gateway_params; };
const backendLabelId = useId();
const commonBackends = [
  { value: "proxy", label: "反向代理" },
  { value: "static", label: "静态文件" },
  { value: "return", label: "返回 / 跳转" },
] as const;
const advancedBackends = [
  { value: "grpc", label: "gRPC" },
  { value: "fastcgi", label: "FastCGI" },
  { value: "uwsgi", label: "uWSGI" },
  { value: "scgi", label: "SCGI" },
  { value: "memcached", label: "Memcached" },
  { value: "status", label: "连接状态" },
  { value: "access", label: "访问控制" },
] as const;
function selectBackend(value: LocationSettings["backend_type"]) {
  props.model.backend_type = value;
  changeBackend();
}
const advancedBackend = computed({
  get: () => advancedBackends.some(item => item.value === props.model.backend_type) ? props.model.backend_type : "",
  set: (value: string) => {
    const option = advancedBackends.find(item => item.value === value);
    if (option) selectBackend(option.value);
  },
});
const backendHelp = computed(() => ({
  proxy: "将请求转发到后端服务，支持 HTTP、HTTPS 与 WebSocket。",
  static: "从指定目录提供网页、图片和其他静态文件。",
  return: "返回固定内容，或使用 3xx 状态码跳转到其他地址。",
  grpc: "将 gRPC 请求转发到后端服务。",
  fastcgi: "连接 FastCGI 服务，例如 PHP-FPM。",
  uwsgi: "连接使用 uWSGI 协议的应用服务。",
  scgi: "连接使用 SCGI 协议的应用服务。",
  memcached: "从 Memcached 读取缓存内容。",
  access: "按允许和拒绝列表控制访问。",
  status: "显示 Nginx 的活动连接和请求统计，请限制访问范围。",
})[props.model.backend_type]);
const pickingDirectory = ref(false);
function aliasDirectoryPath(path: string) {
  if (props.model.static_alias && (props.root || props.directoryPrefix) && path && !path.endsWith("/")) return path + "/";
  return path;
}
function setStaticAlias(event: Event) {
  props.model.static_alias = (event.target as HTMLInputElement).checked;
  props.model.static_path = aliasDirectoryPath(props.model.static_path);
}
const upstreamPathId = useId();
const staticAliasId = `static-alias-${useId()}`;
const autoindexId = useId();
const errorPageId = useId();
const errorPageCodes = [403, 404] as const;
type ErrorPageCode = typeof errorPageCodes[number];
function toggleErrorPages(event: Event) {
  if ((event.target as HTMLInputElement).checked) props.model.error_pages = {};
  else delete props.model.error_pages;
}
function updateErrorPagePath(code: ErrorPageCode, event: Event) {
  const input = event.target as HTMLInputElement;
  const pages = props.model.error_pages!;
  if (input.value) pages[code] = { ...pages[code], path: input.value };
  else delete pages[code];
  input.setCustomValidity(input.value && !validStaticErrorPagePath(input.value) ? "请填写以 / 开头的站内页面路径，例如 /404.html" : "");
}
function updateErrorPageMode(code: ErrorPageCode, mode: string) {
  const page = props.model.error_pages?.[code];
  if (page) page.use_target_status = mode === "target";
}
const listingFormats = ["html", "xml", "json", "jsonp"] as const;
const listingOptions = [
  {key: "autoindex_exact_size", label: "HTML 文件大小", inherit: "沿用上级（默认按字节）", on: "按字节显示（如 12288）", off: "自动换算（K/M/G）"},
  {key: "autoindex_localtime", label: "HTML 修改时间", inherit: "沿用上级（默认 UTC）", on: "服务器本地时间", off: "UTC"},
] as const;
const customListing = ref(false);
watch(() => props.model, model => {
  customListing.value = !!model.autoindex_format || listingOptions.some(({key}) => model[key] != null);
}, { immediate: true });
function toggleListingOptions(event: Event) {
  customListing.value = (event.target as HTMLInputElement).checked;
  if (!customListing.value) {
    delete props.model.autoindex_format;
    for (const {key} of listingOptions) delete props.model[key];
  }
}
const openingAuthorization = ref(false);
const directoryError = ref("");
let disposed = false;
onBeforeUnmount(() => { disposed = true; });
async function selectDirectory() { await directoryAction("select"); }
async function openAuthorization() { await directoryAction("authorize"); }
function isDirectorySelectionCancelled(error: unknown, picker: "select" | "authorize"): boolean {
  // The host picker may reject without a reason when its dialog is dismissed.
  if (error == null || error === "") return true;
  const isCancel = (value: unknown) => typeof value === "string"
    && (/^(cancel|cancelled|canceled|AbortError|取消|用户取消)$/i.test(value.trim())
      // Some fnOS authorization dialogs return only this generic message on dismissal.
      || (picker === "authorize" && value.trim() === "Operation failed"));
  if (isCancel(error)) return true;
  if (typeof error !== "object") return false;
  const reason = error as { name?: unknown; code?: unknown; message?: unknown; msg?: unknown };
  return isCancel(reason.name) || isCancel(reason.code) || isCancel(reason.message) || isCancel(reason.msg);
}
async function pickAuthorizationDirectory(sdk: TrimApp) {
  try {
    const result = await sdk.pickSharedFile({ title: "选择授权目录", okText: "确认授权", multiple: false });
    if (result && result.code !== 0) throw new Error(result.msg || "目录授权失败，请重试。");
  } catch (error) {
    if (isDirectorySelectionCancelled(error, "authorize") || disposed) return;
    // Older hosts only expose the application settings entry.
    if (error instanceof Error && /pickSharedFile.*(?:is not a function|requires appApi)|NotSupportedInExtensionHost: pickSharedFile/.test(error.message)) {
      await sdk.openAppSetting();
      return;
    }
    if (error && typeof error === "object" && "msg" in error && typeof error.msg === "string") throw new Error(error.msg);
    throw error;
  }
}
async function directoryAction(action: "select" | "authorize") {
  if (pickingDirectory.value || openingAuthorization.value) return;
  const busy = action === "select" ? pickingDirectory : openingAuthorization;
  busy.value = true;
  directoryError.value = "";
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const sdk = new TrimApp();
    await Promise.race([
      sdk.ready(),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error("无法连接飞牛，请从飞牛桌面打开应用；也可在应用中心进入 nginx-web 设置。")), 5000);
      }),
    ]);
    clearTimeout(timer);
    if (disposed) return;
    if (sdk.isStandaloneWeb) throw new Error(action === "authorize"
      ? "请在飞牛应用中心打开 nginx-web 的设置，进入“访问权限”添加目录授权。"
      : "请从飞牛桌面打开应用后选择 NAS 目录，或手动填写目录。");
    if (action === "authorize") {
      await pickAuthorizationDirectory(sdk);
      return;
    }
    const paths = await sdk.pickFile({ directory: true, multiple: false, title: "选择静态网站目录", okText: "选择目录" })
      .catch((error: unknown) => {
        if (isDirectorySelectionCancelled(error, "select")) return undefined;
        throw error;
      });
    if (disposed || props.model.backend_type !== "static") return;
    const path = paths?.[0];
    if (!path) return; // Cancellation preserves the current directory.
    if (!path.startsWith("/") || /[\0\r\n]/.test(path)) throw new Error("选择器未返回有效的 NAS 绝对路径，请手动填写目录。");
    props.model.static_path = aliasDirectoryPath(path);
  } catch (error) {
    if (!disposed) directoryError.value = error instanceof Error ? error.message : (action === "authorize" ? "无法打开授权目录选择器，请在应用中心的 nginx-web 设置中添加目录授权。" : "目录选择失败，请重试或手动填写目录。");
  } finally {
    clearTimeout(timer);
    if (!disposed) busy.value = false;
  }
}
</script>

<template>
  <div class="location-settings">
    <div class="field full backend-type-field">
      <label :id="backendLabelId">处理方式</label>
      <div class="backend-choice-content">
        <div class="backend-choices" role="group" :aria-labelledby="backendLabelId">
          <div class="backend-segments">
            <button v-for="option in commonBackends" :key="option.value" type="button"
              :aria-pressed="model.backend_type === option.value" @click="selectBackend(option.value)">
              {{ option.label }}
            </button>
          </div>
          <AppSelect v-model="advancedBackend" class="select backend-more" :class="{ 'is-selected': advancedBackend }" aria-label="更多处理方式">
            <option value="" disabled>更多协议</option>
            <option v-for="option in advancedBackends" :key="option.value" :value="option.value">{{ option.label }}</option>
          </AppSelect>
        </div>
        <p class="backend-type-help">{{ backendHelp }}</p>
      </div>
    </div>
    <slot v-if="root && ['proxy', 'grpc', 'fastcgi', 'uwsgi', 'scgi', 'memcached'].includes(model.backend_type)" name="upstream" />
    <template v-if="!root && ['proxy', 'grpc', 'fastcgi', 'uwsgi', 'scgi', 'memcached'].includes(model.backend_type)">
      <div class="field">
        <label>转发服务组</label>
        <AppSelect v-model="model.upstream_pool_id" class="select">
          <option value="">单个服务器</option>
          <option v-for="pool in upstreamPools.filter((item) => item.protocol === 'http')" :key="pool.id" :value="pool.id">{{ pool.name }}</option>
        </AppSelect>
      </div>
      <div v-if="model.backend_type === 'proxy' || model.backend_type === 'grpc'" class="field">
        <label>协议</label>
        <AppSelect v-model="model.upstream_scheme" class="select"><option value="http">HTTP</option><option value="https">HTTPS</option></AppSelect>
      </div>
      <template v-if="!model.upstream_pool_id">
        <div class="field target-host-field"><label>目标主机</label><input v-model.trim="model.upstream_host" class="input" required /></div>
        <div class="field"><label>目标端口</label><input v-model.number="model.upstream_port" class="input" type="number" min="1" max="65535" required /></div>
      </template>
    </template>

    <div v-if="model.backend_type === 'proxy' && !regex" class="field">
      <label :for="upstreamPathId">上游路径</label>
      <input :id="upstreamPathId" v-model="model.upstream_path" class="input" placeholder="留空保留原请求路径" />
    </div>

    <template v-if="model.backend_type === 'static'">
      <section class="location-settings static-section full" :aria-labelledby="staticAliasId + '-heading'">
        <h4 :id="staticAliasId + '-heading'" class="static-section-heading full">文件查找</h4>
        <div class="field full static-file-field static-directory-field">
          <label :for="staticAliasId + '-path'">静态目录</label>
          <div class="static-directory-picker">
            <input :id="staticAliasId + '-path'" v-model.trim="model.static_path" class="input" :placeholder="exampleRoot" required />
            <button v-if="!standalone" type="button" class="button" :disabled="pickingDirectory || openingAuthorization" @click="selectDirectory">{{ pickingDirectory ? "选择中…" : "选择目录" }}</button>
          </div>
          <span v-if="standalone" class="field-help">{{ container ? "填写已挂载到容器内的目录，例如 /mnt/www。" : "填写服务器上的目录，例如 /srv/www，并在服务配置中允许访问该目录。" }}</span>
          <span v-else class="field-help">静态目录需先授权给 nginx-web。<button type="button" class="directory-authorization-link" :disabled="pickingDirectory || openingAuthorization" @click="openAuthorization">{{ openingAuthorization ? "打开中…" : "前往授权" }}</button></span>
          <span v-if="directoryError" class="field-error" role="alert">{{ directoryError }}</span>
          <div v-if="!root" class="checkbox-row static-alias-option">
            <input :id="staticAliasId" :checked="model.static_alias" type="checkbox" @change="setStaticAlias" />
            <span class="checkbox-label-with-help">
              <label :for="staticAliasId">使用 alias（否则 root）</label>
              <HelpHint label="查看 alias 与 root 的区别" wide>
                <div class="alias-help-content">
                  <strong>配置示例（前缀匹配）</strong>
                  <div>自定义路径：<code>/images/</code></div>
                  <div>静态目录：<code>{{ exampleRoot }}/</code></div>
                  <p>访问 <code>/images/logo.png</code> 时读取：</p>
                  <div class="alias-result"><span>不勾选（root）：</span><code>{{ exampleRoot }}/images/logo.png</code></div>
                  <div class="alias-result"><span>勾选（alias）：</span><code>{{ exampleRoot }}/logo.png</code></div>
                </div>
              </HelpHint>
            </span>
          </div>
        </div>
        <div class="field static-file-field"><label :for="autoindexId + '-index'">首页文件</label><NginxListInput :id="autoindexId + '-index'" v-model="model.index_files" directive="index" class="input" /></div>
        <div class="field static-file-field"><label :for="tryFilesId">Try Files</label><NginxListInput v-model="model.try_files" directive="try_files" class="input" :id="tryFilesId" placeholder="$uri $uri/ /index.html" /></div>
      </section>

      <section class="location-settings static-section full" :aria-labelledby="errorPageId + '-label'">
        <div class="static-section-heading full">
          <div class="checkbox-row">
            <input :id="errorPageId" type="checkbox" :checked="!!model.error_pages" @change="toggleErrorPages" />
            <label :id="errorPageId + '-label'" :for="errorPageId">自定义错误页</label>
            <HelpHint v-if="model.error_pages" label="查看错误页状态码说明" text="例如，403 指向首页时，两种选法都能显示首页。选「页面正常时返回 200」会采用首页的实际状态码，找不到首页时会返回 404。" />
          </div>
        </div>
        <template v-if="model.error_pages">
          <template v-for="code in errorPageCodes" :key="code">
            <div class="field static-file-field">
              <label :for="errorPageId + '-path-' + code">{{ code }} 页面路径</label>
              <input :id="errorPageId + '-path-' + code" class="input" :value="model.error_pages[code]?.path ?? ''"
                :placeholder="code === 403 ? '/index.html' : '/404.html'" @input="updateErrorPagePath(code, $event)" />
            </div>
            <div class="field static-file-field error-page-status-field">
              <label :for="errorPageId + '-mode-' + code">{{ code }} 状态码</label>
              <AppSelect :id="errorPageId + '-mode-' + code" class="select" :disabled="!model.error_pages[code]?.path"
                :model-value="model.error_pages[code]?.use_target_status ? 'target' : 'original'" @update:model-value="updateErrorPageMode(code, $event)">
                <option value="original">{{ code === 403 ? "返回 403（禁止访问）" : "返回 404（未找到）" }}</option>
                <option value="target">页面正常时返回 200</option>
              </AppSelect>
            </div>
          </template>
        </template>
      </section>

      <section class="location-settings static-section full" :aria-labelledby="autoindexId + '-label'">
        <div class="static-section-heading full">
          <div class="checkbox-row">
            <input :id="autoindexId" v-model="model.autoindex" type="checkbox" />
            <label :id="autoindexId + '-label'" :for="autoindexId">开启目录浏览</label>
            <HelpHint label="查看目录浏览说明" text="目录中没有首页文件时，访客可以查看文件和子目录列表。列表页会自动使用 UTF-8 显示中文名称。" />
          </div>
        </div>
        <div v-if="model.autoindex" class="checkbox-row field custom-listing-toggle">
          <input :id="autoindexId + '-custom'" type="checkbox" :checked="customListing" @change="toggleListingOptions" />
          <label :for="autoindexId + '-custom'">自定义目录列表</label>
        </div>
        <template v-if="model.autoindex && customListing">
          <div class="field static-file-field">
            <label :for="autoindexId + '-format'">目录列表格式</label>
            <AppSelect :id="autoindexId + '-format'" class="select" :model-value="model.autoindex_format ?? ''"
              @update:model-value="value => model.autoindex_format = value || undefined">
              <option value="">沿用上级（默认 HTML）</option>
              <option v-for="format in listingFormats" :key="format" :value="format">{{ format.toUpperCase() }}</option>
            </AppSelect>
          </div>
          <template v-if="model.autoindex_format === 'html'">
            <div v-for="field in listingOptions" :key="field.key" class="field static-file-field">
              <label :for="autoindexId + field.key">{{ field.label }}</label>
              <AppSelect :id="autoindexId + field.key" class="select" :model-value="model[field.key] == null ? '' : model[field.key] ? 'on' : 'off'"
                @update:model-value="value => model[field.key] = value === '' ? undefined : value === 'on'">
                <option value="">{{ field.inherit }}</option>
                <option value="on">{{ field.on }}</option>
                <option value="off">{{ field.off }}</option>
              </AppSelect>
            </div>
          </template>
        </template>
      </section>
    </template>
    <template v-if="model.backend_type === 'proxy'">
      <div class="field"><label :for="timeoutId+'-expires'">缓存头 Expires</label><input :id="timeoutId+'-expires'" v-model.trim="model.expires" class="input" placeholder="7d / max / off" /></div>
      <div class="checkbox-row field full"><input :id="timeoutId" type="checkbox" :checked="customTimeout" @change="toggleTimeout" /><label :for="timeoutId">自定义路径超时</label></div>
      <template v-if="customTimeout">
        <div v-for="field in timeoutFields" :key="field.key" class="field timeout-field"><label :for="timeoutId+field.key">{{ field.label }}</label><NginxQuantityInput :id="timeoutId+field.key" unit="seconds" optional class="input" min="1" :max="field.max" placeholder="继承规则" :model-value="model[field.key]" @update:model-value="model[field.key] = $event" @clear="delete model[field.key]" /></div>
      </template>
    </template>
    <template v-if="model.gateway_params">
      <div v-for="(param,i) in model.gateway_params" :key="i" class="field full"><label>协议参数 {{ i+1 }}</label><div class="inline-row"><input v-model="param.name" aria-label="协议参数名" class="input" required /><input v-model="param.value" aria-label="协议参数值" class="input" /></div></div>
    </template>
    <template v-if="model.conditional_return">
      <div class="field"><label>条件变量</label><input v-model="model.conditional_return.variable" class="input" /></div>
      <div class="field"><label>等于</label><input v-model="model.conditional_return.equals" class="input" /></div>
      <div class="field"><label>满足时返回</label><input v-model.number="model.conditional_return.code" class="input" type="number" /></div>
      <div class="field"><label>条件响应内容</label><textarea v-model="model.conditional_return.text" class="textarea"></textarea></div>
    </template>
    <div v-if="model.default_type" class="field"><label>默认内容类型</label><input v-model="model.default_type" class="input" /></div>
    <div v-if="model.limit_req_zone" class="field"><label>请求限流区域</label><input v-model="model.limit_req_zone" class="input" /></div>
    <div v-if="model.limit_req_status" class="field"><label>限流状态码</label><input v-model.number="model.limit_req_status" type="number" class="input" /></div>
    <template v-if="model.backend_type === 'return'">
      <div class="field"><label>状态码</label><input v-model.number="model.return_code" class="input" type="number" min="200" max="599" /></div>
      <div class="field"><label>返回目标 / 内容</label><textarea v-model="model.return_target" class="textarea" rows="1" placeholder="https://example.com$request_uri"></textarea></div>
    </template>

    <details class="path-advanced full">
      <summary>路径高级设置<span>缓存、重写、鉴权与 Header</span></summary>
      <div class="location-settings path-advanced-content">
    <section v-if="model.backend_type === 'static'" class="location-settings static-section full" :aria-labelledby="timeoutId + '-client-cache'">
      <h4 :id="timeoutId + '-client-cache'" class="static-section-heading full">客户端缓存</h4>
      <div class="field static-file-field">
        <label :for="timeoutId + '-expires'">缓存头 Expires</label>
        <input :id="timeoutId + '-expires'" v-model.trim="model.expires" class="input" placeholder="7d / max / off" />
      </div>
    </section>
    <details v-if="model.backend_type === 'proxy'" class="advanced-box full cache-settings-box">
      <summary>缓冲、缓存与大文件切片</summary>
      <div class="form-grid compact-grid">
        <div v-for="field in bufferingFields" :key="field.key" class="field buffering-field">
          <label :for="timeoutId + field.key">{{ field.label }}</label>
          <AppSelect :id="timeoutId + field.key" :model-value="model[field.key] == null ? '' : model[field.key] ? 'on' : 'off'"
            @update:model-value="value => { model[field.key] = value === '' ? undefined : value === 'on'; }" class="select">
            <option value="">继承规则</option><option value="on">开启</option><option value="off">关闭</option>
          </AppSelect>
        </div>
        <div class="checkbox-row full">
          <input :id="timeoutId + '-cache-enabled'" v-model="model.cache.enabled" type="checkbox" />
          <label :for="timeoutId + '-cache-enabled'">启用代理缓存</label>
        </div>
        <template v-if="model.cache.enabled">
          <div class="field"><label>缓存区</label><NginxQuantityInput unit="mib" v-model="model.cache.keys_zone_mb" class="input" min="1" /></div>
          <div class="field"><label>磁盘上限</label><NginxQuantityInput unit="mib" v-model="model.cache.max_size_mb" class="input" min="1" /></div>
          <div class="field"><label>未访问失效</label><NginxQuantityInput unit="minutes" v-model="model.cache.inactive_minutes" class="input" min="1" /></div>
          <div class="field"><label>响应有效期</label><NginxQuantityInput unit="seconds" v-model="model.cache.valid_seconds" class="input" min="1" /></div>
          <div class="field"><label>切片大小</label><NginxQuantityInput unit="kib" v-model="model.cache.slice_kb" class="input" min="0" /><span class="field-help">0 表示不开启切片。</span></div>
          <div class="checkbox-row">
            <input :id="timeoutId + '-cache-stale'" v-model="model.cache.use_stale" type="checkbox" />
            <label :for="timeoutId + '-cache-stale'">故障时使用过期缓存</label>
          </div>
          <div class="field full"><label>缓存 Key</label><input v-model="model.cache.key" class="input" /></div>
          <div class="field full"><label>绕过缓存条件</label><NginxListInput v-model="model.cache.bypass" directive="proxy_cache_bypass" aria-label="绕过缓存条件" class="input" placeholder="$cookie_nocache $arg_nocache" /></div>
        </template>
      </div>
    </details>

    <details class="advanced-box full access-control-box">
      <summary>路径重写与访问控制</summary>
      <div class="form-grid compact-grid">
        <div class="field"><label>允许 IP/CIDR</label><NginxListInput v-model="model.allow" directive="allow" aria-label="允许 IP/CIDR" class="textarea small access-list-textarea" repeated /></div>
        <div class="field"><label>拒绝 IP/CIDR</label><NginxListInput v-model="model.deny" directive="deny" aria-label="拒绝 IP/CIDR" class="textarea small access-list-textarea" repeated /></div>
        <div v-for="(item, index) in model.rewrites" :key="index" class="inline-editor full">
          <input v-model="item.pattern" class="input" placeholder="正则" /><input v-model="item.replacement" class="input" placeholder="目标" />
          <AppSelect v-model="item.flag" class="select rewrite-flag-select"><option value="last">last</option><option value="break">break</option><option value="redirect">302</option><option value="permanent">301</option></AppSelect>
          <button type="button" class="button danger compact" @click="model.rewrites.splice(index, 1)">删除</button>
        </div>
        <button type="button" class="button ghost compact fit" @click="addRewrite">添加 Rewrite</button>
      </div>
    </details>

    <details class="advanced-box full security-settings-box">
      <summary>鉴权、安全与 WebDAV</summary>
      <div class="form-grid compact-grid">
        <p v-if="ruleAuthEnabled" class="field-help full auth-mode-note">已启用规则级“访问认证”，外部 htpasswd 和 Auth Request 已停用。</p>
        <div class="security-toggle-row full">
          <label class="checkbox-row"><input v-model="model.basic_auth" type="checkbox" :disabled="ruleAuthEnabled" /> 外部 htpasswd（兼容）</label>
          <label class="checkbox-row"><input v-model="model.secure_link.enabled" type="checkbox" /> Secure Link</label>
        </div>
        <div class="field full auth-request-field"><label>外部 Auth Request URI</label><input v-model.trim="model.auth_request" class="input" placeholder="/_auth" :disabled="ruleAuthEnabled" /><span class="field-help">仅在已有外部鉴权服务时使用；Nginx 会先请求该 URI，并根据返回状态决定是否放行。普通用户名密码认证请使用上方“访问认证”。</span></div>
        <div v-if="model.basic_auth" class="field"><label>认证提示</label><input v-model="model.basic_auth_realm" class="input" :disabled="ruleAuthEnabled" /></div>
        <div v-if="model.basic_auth" class="field full"><label>htpasswd 绝对路径</label><input v-model.trim="model.basic_auth_file" class="input" :placeholder="standalone ? '/mnt/auth/.htpasswd' : '/vol1/.../.htpasswd'" :disabled="ruleAuthEnabled" required /></div>
        <div v-if="model.secure_link.enabled" class="field"><label>签名参数</label><input v-model.trim="model.secure_link.argument" class="input" /></div>
        <div v-if="model.secure_link.enabled" class="field"><label>签名密钥</label><input v-model="model.secure_link.secret" class="input" type="password" required /></div>
        <label v-if="model.backend_type === 'static'" class="checkbox-row field"><input v-model="model.dav.enabled" type="checkbox" /> WebDAV 写入</label>
        <div v-if="model.dav.enabled" class="field"><label>允许方法</label><NginxListInput v-model="model.dav.methods" directive="dav_methods" aria-label="允许方法" class="input" /></div>
        <label v-if="model.dav.enabled" class="checkbox-row field"><input v-model="model.dav.create_full_put_path" type="checkbox" /> 自动创建 PUT 目录</label>
      </div>
    </details>

    <details class="advanced-box full header-processing-box">
      <summary>Header、内容处理与旁路</summary>
      <div class="form-grid compact-grid">
        <section class="header-editor-group full" aria-label="请求 Header">
          <header class="editor-group-header">
            <div><strong>请求 Header</strong><span>控制转发给后端的请求头</span></div>
            <button type="button" class="button compact header-add-button" @click="addHeader('request_headers')">添加请求 Header</button>
          </header>
          <template v-if="model.backend_type === 'proxy'">
            <div class="field"><label :for="timeoutId+'-http-version'">转发 HTTP 版本</label>
              <AppSelect :id="timeoutId+'-http-version'" :model-value="model.proxy_http_version || '1.1'" @update:model-value="model.proxy_http_version = $event" class="select"><option value="1.1">1.1</option><option value="1.0">1.0</option></AppSelect>
            </div>
            <div class="checkbox-row"><input :id="timeoutId+'-explicit-headers'" v-model="model.explicit_proxy_headers" type="checkbox" /><label :for="timeoutId+'-explicit-headers'">仅使用本路径配置的代理请求头</label></div>
          </template>
          <p v-if="model.request_headers.length === 0" class="editor-empty">未配置请求 Header。</p>
          <div v-for="(item, index) in model.request_headers" :key="`req-${index}`" class="inline-editor header-editor-row">
            <input v-model.trim="item.name" class="input" aria-label="请求 Header 名称" placeholder="Header 名称" /><input v-model="item.value" class="input" aria-label="请求 Header 值" placeholder="值；空值表示不转发" /><button type="button" class="button danger-ghost compact" @click="model.request_headers.splice(index, 1)">删除</button>
          </div>
        </section>
        <section class="header-editor-group full" aria-label="响应 Header">
          <header class="editor-group-header">
            <div><strong>响应 Header</strong><span>添加返回给客户端的响应头</span></div>
            <button type="button" class="button compact header-add-button" @click="addHeader('response_headers')">添加响应 Header</button>
          </header>
          <p v-if="model.response_headers.length === 0" class="editor-empty">未配置响应 Header。</p>
          <div v-for="(item, index) in model.response_headers" :key="`resp-${index}`" class="inline-editor header-editor-row response-header-row">
            <input v-model.trim="item.name" class="input" aria-label="响应 Header 名称" placeholder="Header 名称" /><input v-model="item.value" class="input" aria-label="响应 Header 值" placeholder="值" /><label class="checkbox-row"><input v-model="item.always" type="checkbox" />always</label><button type="button" class="button danger-ghost compact" @click="model.response_headers.splice(index, 1)">删除</button>
          </div>
        </section>
        <section class="header-editor-group full" aria-label="内容替换">
          <header class="editor-group-header">
            <div><strong>内容替换</strong><span>替换响应正文中的指定内容</span></div>
            <button type="button" class="button compact header-add-button" @click="model.sub_filters.push({ search: '', replacement: '' })">添加内容替换</button>
          </header>
          <p v-if="model.sub_filters.length === 0" class="editor-empty">未配置内容替换。</p>
          <div v-for="(item, index) in model.sub_filters" :key="`sub-${index}`" class="inline-editor header-editor-row">
            <input v-model="item.search" class="input" aria-label="替换前内容" placeholder="替换前" /><input v-model="item.replacement" class="input" aria-label="替换后内容" placeholder="替换后" /><button type="button" class="button danger-ghost compact" @click="model.sub_filters.splice(index, 1)">删除</button>
          </div>
        </section>
        <div class="editor-group-divider full">
          <strong>旁路与响应处理</strong><span>配置追加内容、镜像、SSI 与 Referer 校验</span>
        </div>
        <div class="field"><label>响应前追加 URI</label><input v-model.trim="model.addition_before" class="input" placeholder="/_before" /></div>
        <div class="field"><label>响应后追加 URI</label><input v-model.trim="model.addition_after" class="input" placeholder="/_after" /></div>
        <div class="field"><label>镜像 URI</label><input v-model.trim="model.mirror" class="input" placeholder="/_mirror" /></div>
        <label class="checkbox-row field"><input v-model="model.mirror_request_body" type="checkbox" /> 镜像请求体</label>
        <label class="checkbox-row field"><input v-model="model.ssi" type="checkbox" /> 开启 SSI</label>
        <div class="field"><label>允许 Referer</label><NginxListInput v-model="model.valid_referers" :legacy-raw="!model.native_referer_args" @update:model-value="model.native_referer_args = true" directive="valid_referers" aria-label="允许 Referer" class="input" placeholder="none blocked server_names" /></div>
        <label class="checkbox-row field"><input v-model="model.deny_invalid_referer" type="checkbox" /> 拒绝无效 Referer</label>
      </div>
    </details>
      </div>
    </details>
  </div>
</template>

<style scoped>
.buffering-field > label { font-weight: 600; color: var(--text); }
.cache-settings-box .checkbox-row input { margin: 0; }
.rule-modal .rule-form-grid .location-settings > .timeout-field { display:grid;grid-template-columns:max-content minmax(0,1fr);align-items:center;gap:8px; }
.timeout-field label { color:var(--text);font-weight:600; }
.timeout-field input { min-width:0;width:100%; }
.rule-modal .rule-form-grid .location-settings > .static-file-field {
  display: grid;
  grid-template-columns: min(104px, 36%) minmax(0, 1fr);
  align-items: center;
  gap: 8px;
}
.rule-modal .rule-form-grid .location-settings > .static-file-field > label:first-child {
  justify-content: flex-end;
  text-align: right;
  color: var(--text);
  font-weight: 600;
}
.rule-modal .rule-form-grid .static-file-field > :is(.input, .select) { min-width: 0; width: 100%; }
@media (max-width: 380px) {
  .rule-modal .rule-form-grid .location-settings > .error-page-status-field { grid-template-columns: max-content minmax(0, 1fr); }
}

.location-settings { column-gap: 28px; }
.static-section { min-width: 0; margin-top: 6px; column-gap: 36px; }
.static-section-heading { display: flex; align-items: center; gap: 12px; margin: 0; color: var(--text); font-size: 14px; font-weight: 650; }
.static-section-heading::after { content: ""; flex: 1; border-top: 1px solid var(--line); }
.static-section .checkbox-row input { flex: none; margin: 0; }
.static-section .checkbox-row label { color: var(--text); font-weight: 600; cursor: pointer; }
.custom-listing-toggle { padding-inline-start: 25px; }
.rule-modal .rule-form-grid .location-settings > .checkbox-row.field { display: flex; flex-direction: row; align-items: center; justify-content: flex-start; gap: 8px; }
.backend-choice-content { min-width: 0; }
.backend-choices { display: flex; align-items: flex-start; flex-wrap: wrap; gap: 10px; }
.backend-segments { display: inline-flex; max-width: 100%; border: 1px solid var(--line-strong); border-radius: 8px; overflow: hidden; }
.backend-segments > button { appearance: none; min-height: 36px; padding: 7px 16px; border: 0; border-right: 1px solid var(--line-strong); background: transparent; color: var(--text-muted); font: inherit; font-size: 14px; font-weight: 600; white-space: nowrap; cursor: pointer; }
.backend-segments > button:last-child { border-right: 0; }
.backend-segments > button:hover { color: var(--accent); background: var(--accent-soft); }
.backend-segments > button[aria-pressed="true"] { background: var(--accent); color: #fff; font-weight: 700; }
.backend-segments > button:focus-visible { outline: 2px solid var(--accent); outline-offset: -3px; }
.rule-modal .rule-form-grid .backend-more { width: auto; min-width: 130px; height: 30px; min-height: 30px; }
.backend-more.is-selected { border-color: var(--accent); color: var(--accent); background: var(--accent-soft); }
.backend-type-help { margin: 8px 0 0; color: var(--text-muted); font-size: 12px; line-height: 1.6; }
@media (max-width: 760px) {
  .backend-segments { width: 100%; }
  .backend-segments > button { flex: 1; padding-inline: 10px; }
}

.checkbox-label-with-help { display: inline-flex; align-items: center; gap: 8px; }
.alias-help-content p { margin: 8px 0; }
.alias-help-content p:last-child { margin-bottom: 0; }
.alias-result { display: flex; flex-wrap: wrap; }
.path-advanced { border-top: 1px solid var(--line); margin-top: 8px; padding-top: 10px; }
.path-advanced > summary { cursor: pointer; color: var(--text); font-size: 13px; }
.path-advanced > summary span { margin-left: 12px; color: var(--text-muted); font-size: 12px; }
.path-advanced-content { padding-top: 12px; }
.directory-authorization-link { border: 0; background: transparent; color: var(--accent, #168354); font: inherit; padding: 2px 4px; margin-left: 4px; cursor: pointer; text-decoration: underline; text-underline-offset: 3px; }
.directory-authorization-link:disabled { opacity: .55; cursor: wait; }
.directory-authorization-link:focus-visible { outline: 2px solid currentColor; outline-offset: 2px; border-radius: 3px; }
.rule-modal .rule-form-grid .location-settings > .static-directory-field { grid-template-columns: min(104px, 36%) minmax(0, 1fr); align-items: start; row-gap: 4px; }
.static-directory-picker { display: flex; align-items: center; gap: 8px; min-width: 0; }
.rule-modal .rule-form-grid .static-directory-picker .input { flex: 1; min-width: 0; }
.static-directory-picker .button { flex: none; white-space: nowrap; min-height: var(--control-height); }
.static-alias-option { grid-area: 1 / 3; margin-left: 16px; }
@media (max-width: 760px) {
  .static-alias-option { grid-area: auto / 1 / auto / -1; margin-left: 0; }
  .static-directory-picker { flex-wrap: wrap; }
  .rule-modal .rule-form-grid .static-directory-picker .input { flex-basis: 12ch; }
}
.auth-mode-note { margin: 0; color: var(--warning); }
.header-editor-group { display: grid; gap: 7px; padding: 10px; border: 1px solid var(--line); border-radius: 9px; background: color-mix(in srgb, var(--surface-soft) 72%, var(--surface)); }
.editor-group-header { display: flex; align-items: center; justify-content: space-between; gap: 14px; }
.editor-group-header > div { min-width: 0; display: flex; align-items: baseline; gap: 10px; }
.editor-group-header strong, .editor-group-divider strong { font-size: 13px; color: var(--text); }
.editor-group-header span, .editor-group-divider span, .editor-empty { color: var(--text-muted); font-size: 12px; }
.header-editor-row { grid-template-columns: minmax(120px, .8fr) minmax(180px, 1.4fr) auto; }
.response-header-row { grid-template-columns: minmax(120px, .8fr) minmax(180px, 1.4fr) auto auto; }
.editor-empty { margin: 0; padding: 3px 2px; }
.editor-group-divider { display: flex; align-items: baseline; gap: 10px; padding: 8px 2px 0; border-top: 1px solid var(--line); }
@media (max-width: 760px) {
  .editor-group-header, .editor-group-header > div, .editor-group-divider { align-items: flex-start; }
  .editor-group-header > div, .editor-group-divider { flex-direction: column; gap: 2px; }
  .header-editor-row, .response-header-row { grid-template-columns: minmax(0, 1fr); }
}
</style>
