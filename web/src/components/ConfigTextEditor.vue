<script setup lang="ts">
import { computed, onMounted, onBeforeUnmount, ref } from "vue";

defineProps<{ readonly?: boolean }>();
const content = defineModel<string>({ required: true });
const editor = ref<HTMLTextAreaElement>();
const scrollTop = ref(0);
const height = ref(0);
const rowHeight = 22;
const count = computed(() => content.value.split("\n").length);
const first = computed(() => Math.floor(scrollTop.value / rowHeight));
const visible = computed(() => Math.max(0, Math.min(count.value - first.value, Math.ceil(height.value / rowHeight) + 1)));
let observer: ResizeObserver | undefined;

onMounted(() => {
  const el = editor.value!;
  observer = new ResizeObserver(() => { height.value = el.clientHeight; });
  observer.observe(el);
});
onBeforeUnmount(() => observer?.disconnect());

function toggleLineComment(event: KeyboardEvent) {
  const el = editor.value!;
  if (el.readOnly || event.isComposing || event.altKey || event.shiftKey ||
      !(event.metaKey || event.ctrlKey) || (event.key !== "/" && event.code !== "Slash")) return;
  event.preventDefault();

  const { value, selectionStart: start, selectionEnd: end, selectionDirection } = el;
  const from = start === 0 ? 0 : value.lastIndexOf("\n", start - 1) + 1;
  // A selection ending at the next line's first column excludes that line.
  const newline = value.indexOf("\n", end > start ? end - 1 : end);
  const to = newline < 0 ? value.length : newline;
  const lines = value.slice(from, to).split("\n");
  const nonblank = lines.filter(line => /\S/.test(line));
  const uncomment = nonblank.length > 0 && nonblank.every(line => /^[ \t]*#/.test(line));
  let offset = from;
  let nextStart = start;
  let nextEnd = end;
  const replacement = lines.map(line => {
    const lineStart = offset;
    offset += line.length + 1;
    if (lines.length > 1 && !/\S/.test(line)) return line;
    const indent = line.match(/^[ \t]*/)![0].length;
    const body = line.slice(indent);
    const removed = uncomment ? (body.startsWith("# ") ? 2 : 1) : 0;
    const prefix = uncomment ? "" : "# ";
    const at = lineStart + indent;
    function shift(position: number) {
      return position < at ? 0 : prefix.length - Math.min(position - at, removed);
    }
    if (start !== at || start === end) nextStart += shift(start);
    nextEnd += shift(end);
    return line.slice(0, indent) + prefix + body.slice(removed);
  }).join("\n");
  if (replacement === value.slice(from, to) || value.length - (to - from) + replacement.length > el.maxLength) return;

  const { scrollTop, scrollLeft } = el;
  el.setSelectionRange(from, to);
  // A native edit emits input for v-model and keeps the toggle in the undo stack.
  if (!document.execCommand(replacement ? "insertText" : "delete", false, replacement)) {
    el.setRangeText(replacement, from, to);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  }
  el.setSelectionRange(nextStart, nextEnd, selectionDirection);
  el.scrollTo(scrollLeft, scrollTop);
}

function focusLine(line: number) {
  const el = editor.value!;
  // Textarea selection offsets refer to its LF-normalized UTF-16 value.
  const lines = el.value.split("\n");
  const index = Math.min(Math.max(line - 1, 0), lines.length - 1);
  let offset = 0;
  for (let i = 0; i < index; i++) offset += lines[i].length + 1;
  offset += lines[index].match(/^[ \t]*/)![0].length;
  el.focus();
  el.setSelectionRange(offset, offset);
  el.scrollTop = Math.max(0, index * rowHeight - el.clientHeight / 3);
  scrollTop.value = el.scrollTop;
}
defineExpose({ focusLine });
</script>

<template>
  <div class="config-text-editor" :style="{ '--row-height': rowHeight + 'px' }">
    <div class="gutter" aria-hidden="true" :style="{ width: String(count).length + 'ch' }">
      <div :style="{ transform: 'translateY(' + (8 - scrollTop % rowHeight) + 'px)' }">
        <div v-for="n in visible" :key="first + n">{{ first + n }}</div>
      </div>
    </div>
    <textarea id="custom-config-content" ref="editor" v-model="content" :readonly="readonly" class="textarea" required
      spellcheck="false" wrap="off" maxlength="1048576" aria-keyshortcuts="Control+/ Meta+/"
      @keydown="toggleLineComment" @scroll="scrollTop = editor!.scrollTop"></textarea>
  </div>
</template>

<style scoped>
.config-text-editor { display: flex; min-width: 0; overflow: hidden; border: 1px solid var(--line-strong); border-radius: var(--control-radius); font: 14px/var(--row-height) ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.config-text-editor:focus-within { border-color: var(--accent); }
.gutter { position: relative; overflow: hidden; box-sizing: content-box; flex: none; padding: 0 8px; border-right: 1px solid var(--line-strong); color: var(--text-muted); text-align: right; user-select: none; }
.gutter > div { position: absolute; right: 8px; top: 0; }
.config-text-editor textarea { flex: 1; min-width: 0; min-height: min(52vh, 520px); padding: 8px; border: 0; border-radius: 0; margin: 0; font: inherit; tab-size: 4; resize: vertical; white-space: pre; overscroll-behavior-y: none; }
</style>
