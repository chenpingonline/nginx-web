/* Generic opt-in gateway subpath compatibility. Upstream-specific code is not injected. */
(() => {
  "use strict";
  const prefix = __GATEWAY_PREFIX__;
  const namespace = __GATEWAY_COOKIE_PREFIX__;
  const target = new URL(__GATEWAY_TARGET__);
  const scopedURL = value => {
    if (typeof value !== "string" && !(value instanceof URL)) return value;
    if (/^(#|\?|data:|blob:|mailto:|tel:|javascript:)/i.test(String(value))) return value;
    try {
      const url = new URL(String(value), document.baseURI);
      if (!["http:", "https:", "ws:", "wss:"].includes(url.protocol)) return value;
      const isUpstream = url.host === target.host;
      if (url.host !== location.host && !isUpstream) return value;
      if (isUpstream) {
        const publicURL = new URL(document.baseURI);
        url.hostname = publicURL.hostname;
        url.port = publicURL.port;
        url.protocol = ["ws:", "wss:"].includes(url.protocol) ? (location.protocol === "https:" ? "wss:" : "ws:") : location.protocol;
      }
      if (url.pathname !== prefix && !url.pathname.startsWith(prefix + "/")) {
        const base = target.pathname.replace(/\/$/, "");
        if (base && (url.pathname === base || url.pathname.startsWith(base + "/"))) url.pathname = url.pathname.slice(base.length) || "/";
        url.pathname = prefix + url.pathname;
      }
      return url.href;
    } catch { return value; }
  };
  // Inline styles set by frameworks reach the CSSOM after the HTML response was rewritten.
  // Skip comments and quoted CSS strings, including content: "url(...)".
  const cssTokens = /\/\*[\s\S]*?\*\/|"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|\burl\(\s*(?:"((?:\\[\s\S]|[^"\\])*)"|'((?:\\[\s\S]|[^'\\])*)'|((?:\\[\s\S]|[^"'()\s\\])+))\s*\)/gi;
  function scopedStyle(value) {
    if (typeof value !== "string" || !/url\(/i.test(value)) return value;
    return value.replace(cssTokens, (token, doubleQuoted, singleQuoted, bare, offset) => {
      const url = doubleQuoted ?? singleQuoted ?? bare;
      if (!url || /[\w-]/.test(value.charAt(offset - 1)) || !/^(?:\/|https?:\/\/)/i.test(url) || url.includes("\\") || url.startsWith(prefix + "/")) return token;
      const scoped = scopedURL(url);
      return scoped === url ? token : "url(" + JSON.stringify(scoped) + ")";
    });
  }
  const declaration = window.CSSStyleDeclaration?.prototype;
  if (declaration) {
    const setProperty = declaration.setProperty;
    declaration.setProperty = function(name, value, priority) {
      return setProperty.call(this, name, scopedStyle(value), priority);
    };
    const cssText = Object.getOwnPropertyDescriptor(declaration, "cssText");
    if (cssText?.set) Object.defineProperty(declaration, "cssText", {
      ...cssText, set(value) { cssText.set.call(this, scopedStyle(value)); }
    });

    // Some engines expose CSS properties as named properties on each declaration,
    // others provide native accessors on the declaration's prototype.
    const style = document.documentElement.style;
    const prototype = Object.getPrototypeOf(style);
    for (const name of ["background", "background-image", "border-image", "border-image-source", "list-style", "list-style-image", "mask", "mask-image", "-webkit-mask-image", "cursor"]) {
      const camel = name.replace(/^-webkit/, "webkit").replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      for (const property of new Set([camel, name])) {
        if (!(property in style)) continue;
        let owner = prototype;
        while (owner && !Object.hasOwn(owner, property)) owner = Object.getPrototypeOf(owner);
        const native = owner && Object.getOwnPropertyDescriptor(owner, property);
        if (native && (!native.configurable || !native.set)) continue;
        Object.defineProperty(owner || prototype, property, {
          configurable: true, enumerable: native?.enumerable ?? true,
          get: native?.get ?? function() { return this.getPropertyValue(name); },
          set(value) {
            if (native) native.set.call(this, scopedStyle(value));
            else setProperty.call(this, name, scopedStyle(value), "");
          }
        });
      }
    }
  }
  const fetchOriginal = window.fetch;
  window.fetch = function(input, init) {
    if (input instanceof Request) return fetchOriginal.call(this, new Request(scopedURL(input.url), input), init);
    return fetchOriginal.call(this, scopedURL(input), init);
  };
  const open = XMLHttpRequest.prototype.open;
  XMLHttpRequest.prototype.open = function(method, url, ...args) { return open.call(this, method, scopedURL(url), ...args); };
  for (const method of ["pushState", "replaceState"]) {
    const original = history[method];
    history[method] = function(state, title, url) { return original.call(this, state, title, url == null ? url : scopedURL(url)); };
  }
  if (window.WebSocket) {
    const Original = window.WebSocket;
    window.WebSocket = class extends Original { constructor(url, protocols) { super(scopedURL(url), protocols); } };
  }
  if (window.EventSource) {
    const Original = window.EventSource;
    window.EventSource = class extends Original { constructor(url, options) { super(scopedURL(url), options); } };
  }
  const windowOpen = window.open;
  window.open = function(url, ...args) { return windowOpen.call(this, scopedURL(url), ...args); };
  // Dynamic resources and form submissions stay inside this service.

  for (const [prototype, property] of [[HTMLLinkElement.prototype, "href"], [HTMLScriptElement.prototype, "src"], [HTMLImageElement.prototype, "src"], [HTMLFormElement.prototype, "action"], [HTMLAnchorElement.prototype, "href"], [HTMLIFrameElement.prototype, "src"], [HTMLSourceElement.prototype, "src"], [HTMLVideoElement.prototype, "poster"]]) {
    const descriptor = Object.getOwnPropertyDescriptor(prototype, property);
    if (!descriptor?.set) continue;
    Object.defineProperty(prototype, property, { ...descriptor, set(value) { descriptor.set.call(this, scopedURL(value)); } });
  }
  const setAttribute = Element.prototype.setAttribute;
  Element.prototype.setAttribute = function(name, value) {
    const key = String(name).toLowerCase();
    if (key === "style") value = scopedStyle(value);
    else if (["src", "href", "action", "poster"].includes(key)) value = scopedURL(value);
    return setAttribute.call(this, name, value);
  };
  // Covers links/forms created via innerHTML without touching Hash navigation.
  document.addEventListener("click", event => {
    const anchor = event.target?.closest?.("a[href]");
    if (anchor) {
      const href = anchor.getAttribute("href");
      if (href && !href.startsWith("#")) anchor.setAttribute("href", scopedURL(href));
    }
  }, true);
  document.addEventListener("submit", event => {
    const form = event.target;
    if (form instanceof HTMLFormElement) {
      const action = form.getAttribute("action");
      if (action) form.setAttribute("action", scopedURL(action));
    }
  }, true);
  // Expose only this service's cookie namespace to upstream scripts.
  const cookie = Object.getOwnPropertyDescriptor(Document.prototype, "cookie");
  if (cookie?.get && cookie?.set) Object.defineProperty(document, "cookie", {
    configurable: true,
    get() { return cookie.get.call(document).split(/;\s*/).filter(item => item.startsWith(namespace)).map(item => item.slice(namespace.length)).join("; "); },
    set(value) {
      const parts = String(value).split(";");
      const first = parts.shift();
      if (!first || first.indexOf("=") <= 0) return;
      const attributes = parts.filter(item => !/^\s*(path|domain)\s*=/i.test(item));
      cookie.set.call(document, namespace + first.trim() + "; Path=" + prefix + "/;" + attributes.join(";"));
    }
  });
  // Namespace persisted UI/session state so unrelated devices do not collide.
  for (const property of ["localStorage", "sessionStorage"]) {
    let storage;
    try { storage = window[property]; } catch { continue; }
    const keys = () => Array.from({length: storage.length}, (_, i) => storage.key(i)).filter(key => key?.startsWith(namespace));
    const api = {
      getItem: key => storage.getItem(namespace + key),
      setItem: (key, value) => storage.setItem(namespace + key, value),
      removeItem: key => storage.removeItem(namespace + key),
      clear: () => keys().forEach(key => storage.removeItem(key)),
      key: index => keys()[index]?.slice(namespace.length) ?? null,
      get length() { return keys().length; }
    };
    Object.defineProperty(window, property, { configurable: true, value: new Proxy(api, {
      get(target, key) { return key in target ? Reflect.get(target, key) : storage.getItem(namespace + String(key)); },
      set(target, key, value) { storage.setItem(namespace + String(key), value); return true; },
      deleteProperty(target, key) { storage.removeItem(namespace + String(key)); return true; },
      ownKeys() { return keys().map(key => key.slice(namespace.length)); },
      getOwnPropertyDescriptor(target, key) {
        const value = storage.getItem(namespace + String(key));
        return value === null ? undefined : { configurable: true, enumerable: true, writable: true, value };
      }
    }) });
  }
})();
