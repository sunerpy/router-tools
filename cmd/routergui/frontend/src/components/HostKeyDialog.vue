<script setup lang="ts">
import { computed, inject } from "vue";
import ConfirmDialog from "./ConfirmDialog.vue";

const store = inject("operations") as any;
const visible = computed({
  get: () => Boolean(store.hostKeyPrompt),
  set: () => store.resolveHostKey(false),
});
const fromAgent = computed(() => store.hostKeyPrompt?.source === "agent");
// A changed key carries the fingerprints stored for this address (spec §9.3 item 2).
const previous = computed<string[]>(() => store.hostKeyPrompt?.previous_fingerprints ?? []);
const changed = computed(() => previous.value.length > 0);
const title = computed(() => {
  if (changed.value)
    return fromAgent.value ? "Agent 操作遇到已变化的 SSH 主机密钥" : "SSH 主机密钥已变化";
  return fromAgent.value ? "Agent 操作遇到未知的 SSH 主机密钥" : "未知 SSH 主机密钥";
});
const description = computed(() => {
  const prompt = store.hostKeyPrompt;
  if (!prompt) return "";
  const origin = fromAgent.value ? `来源：Agent 发起的操作 ${prompt.operation_id}\n` : "";
  const waiting = store.hostKeyWaiting
    ? `\n另有 ${store.hostKeyWaiting} 个主机密钥等待确认，处理完这个后逐个显示。`
    : "";
  if (changed.value) {
    return (
      `${origin}主机：${prompt.address}\n算法：${prompt.algorithm}\n已保存：${previous.value.join("、")}\n现在：${prompt.fingerprint}\n` +
      "路由器重置或更换固件后会换用新密钥；RD08 没有用软固化保存密钥时，每次重启也会换。网络里的其他设备也可能冒充路由器。" +
      `只有确认这次变化在预期之内时才替换；取消会保留已保存的密钥，这次操作以主机密钥不符结束。${waiting}`
    );
  }
  return `${origin}主机：${prompt.address}\n算法：${prompt.algorithm}\n指纹：${prompt.fingerprint}\n请核对完整指纹。仅在确认其属于该路由器时接受；接受后会写入 known_hosts，之后自动信任这个密钥。${waiting}`;
});
</script>

<template>
  <ConfirmDialog
    v-model="visible"
    :title="title"
    :description="description"
    :danger="changed"
    mono-description
    :confirm-label="changed ? '替换为新密钥' : '接受并保存此密钥'"
    @confirm="store.resolveHostKey(true)"
    @cancel="store.resolveHostKey(false)"
  />
</template>
