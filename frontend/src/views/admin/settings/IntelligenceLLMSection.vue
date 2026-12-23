<template>
  <section class="card" data-testid="intelligence-llm-settings">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 id="settings-section-intelligence-llm" tabindex="-1" class="text-lg font-semibold text-gray-900 dark:text-white">
        智商分流 LLM 分类器
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        正则未命中时调用 /v1/responses 分类；单轮（文本/图片/图文）和多轮请求可按下方配置判断是否属于智商测试题。
      </p>
    </div>
    <div class="space-y-4 p-6">
      <p v-if="loading" class="text-sm text-gray-500">加载中...</p>
      <template v-else-if="settings">
        <div v-if="metrics" class="rounded-lg border border-gray-200 p-4 dark:border-dark-600">
          <div class="mb-2 flex items-center justify-between gap-2">
            <span class="text-sm font-medium text-gray-900 dark:text-white">实时指标（本实例启动后）</span>
            <button type="button" class="btn btn-secondary btn-sm" @click="load">刷新指标</button>
          </div>
          <div class="grid grid-cols-2 gap-2 text-xs md:grid-cols-4 lg:grid-cols-6">
            <div>总请求：{{ metrics.requests_total }}</div>
            <div>正则命中：{{ metrics.regex_matched_total }}</div>
            <div>正则未命中：{{ metrics.regex_miss_total }}</div>
            <div>单轮：{{ metrics.single_turn_total }}</div>
            <div>多轮：{{ metrics.multi_turn_total }}</div>
            <div>含图：{{ metrics.image_requests_total }}</div>
            <div>LLM 调用：{{ metrics.llm_calls_total }}</div>
            <div>缓存命中：{{ metrics.llm_cache_hits_total }}</div>
            <div>LLM 真：{{ metrics.llm_true_total }}</div>
            <div>LLM 假：{{ metrics.llm_false_total }}</div>
            <div>LLM 错误：{{ metrics.llm_errors_total }}</div>
            <div>超时：{{ metrics.llm_timeouts_total }}</div>
            <div>429：{{ metrics.llm_http_429_total }}</div>
            <div>禁用/跳过：{{ metrics.classifier_disabled_total }}/{{ metrics.classifier_skipped_total }}</div>
            <div>平均延迟：{{ metrics.llm_latency_count ? Math.round(metrics.llm_latency_sum_ms / metrics.llm_latency_count) : 0 }}ms</div>
            <div>最大延迟：{{ metrics.llm_latency_max_ms }}ms</div>
            <div>粘性复用：{{ metrics.llm_sticky_hits_total }}</div>
            <div>Redis错误/锁等待/回退：{{ metrics.llm_shared_cache_errors_total }}/{{ metrics.llm_shared_lock_waits_total }}/{{ metrics.llm_shared_lock_fallbacks_total }}</div>
          </div>
        </div>
        <div v-if="error" class="rounded border border-red-300 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-800 dark:bg-red-950 dark:text-red-200">{{ error }}</div>
        <div v-if="success" class="rounded border border-emerald-300 bg-emerald-50 px-3 py-2 text-sm text-emerald-700 dark:border-emerald-800 dark:bg-emerald-950 dark:text-emerald-200">{{ success }}</div>

        <div class="flex flex-wrap items-center gap-6">
          <label class="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input v-model="settings.enabled" type="checkbox" class="h-4 w-4 rounded border-gray-300" />
            启用 LLM 分流器
          </label>
          <label class="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input v-model="settings.shadow_mode" type="checkbox" class="h-4 w-4 rounded border-gray-300" />
            仅记录结果（Shadow 模式）
          </label>
          <label class="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input v-model="settings.disable_sticky_reuse" type="checkbox" class="h-4 w-4 rounded border-gray-300" />
            禁用多轮粘性复用
          </label>
        </div>

        <div class="grid gap-3 md:grid-cols-2">
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            分类器接口地址
            <input v-model="settings.endpoint" class="input mt-1 w-full font-mono" placeholder="http://107.178.98.218:8443/v1/responses" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            模型
            <input v-model="settings.model" class="input mt-1 w-full font-mono" placeholder="gpt-6-luna" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300 md:col-span-2">
            分类器 API Key（留空表示保留当前 Key）
            <input
              v-model="apiKey"
              type="password"
              class="input mt-1 w-full font-mono"
              autocomplete="new-password"
              :placeholder="settings.api_key_configured ? `当前已配置：${settings.api_key_preview}（留空不修改）` : '输入 new-api Token'"
            />
          </label>
        </div>

        <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            文本超时 ms
            <input v-model.number="settings.timeout_ms" type="number" min="100" max="60000" class="input mt-1 w-full" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            图片超时 ms
            <input v-model.number="settings.image_timeout_ms" type="number" min="100" max="120000" class="input mt-1 w-full" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            缓存 TTL 秒
            <input v-model.number="settings.cache_ttl_seconds" type="number" min="0" max="604800" class="input mt-1 w-full" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            最大输出 token
            <input v-model.number="settings.max_output_tokens" type="number" min="32" max="4096" class="input mt-1 w-full" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            单轮策略
            <select v-model="settings.single_turn_mode" class="input mt-1 w-full">
              <option value="candidate">仅候选分类</option>
              <option value="always">总是分类</option>
              <option value="off">关闭</option>
            </select>
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            多轮策略
            <select v-model="settings.multi_turn_mode" class="input mt-1 w-full">
              <option value="all">全部多轮分类</option>
              <option value="candidate">仅候选多轮</option>
              <option value="off">关闭</option>
            </select>
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            最大输入字符
            <input v-model.number="settings.max_input_runes" type="number" min="100" max="200000" class="input mt-1 w-full" />
          </label>
          <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
            最大图片数
            <input v-model.number="settings.max_images" type="number" min="0" max="8" class="input mt-1 w-full" />
          </label>
        </div>

        <label class="block text-sm font-medium text-gray-700 dark:text-gray-300">
          分类器 Prompt（支持变种题规则；保存后立即生效）
          <textarea v-model="settings.prompt" rows="18" class="input mt-1 w-full font-mono text-xs leading-5" />
        </label>

        <div class="flex flex-wrap items-center gap-2">
          <button type="button" class="btn btn-primary btn-sm" :disabled="saving" @click="save">
            {{ saving ? '保存中...' : '保存 LLM 分类器配置' }}
          </button>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="saving || !settings.default_prompt" @click="resetPrompt">
            恢复默认 Prompt
          </button>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="saving" @click="load">
            重新加载
          </button>
        </div>
      </template>
      <template v-else>
        <p class="text-sm text-red-600 dark:text-red-400">{{ error || '加载失败' }}</p>
        <button type="button" class="btn btn-secondary btn-sm" @click="load">重试</button>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import {
  getIntelligenceLLMMetrics,
  getIntelligenceLLMSettings,
  saveIntelligenceLLMSettings,
  type IntelligenceLLMMetrics,
  type IntelligenceLLMSettings,
  type IntelligenceLLMSaveRequest,
} from '@/api/admin/intelligenceLLM'

const settings = ref<IntelligenceLLMSettings | null>(null)
const metrics = ref<IntelligenceLLMMetrics | null>(null)
const apiKey = ref('')
const loading = ref(true)
const saving = ref(false)
const error = ref('')
const success = ref('')

async function load() {
  loading.value = true
  error.value = ''
  try {
    settings.value = await getIntelligenceLLMSettings()
    metrics.value = await getIntelligenceLLMMetrics()
  } catch (e: any) {
    error.value = e?.response?.data?.message || e?.message || '加载失败'
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!settings.value) return
  saving.value = true
  error.value = ''
  success.value = ''
  try {
    const s = settings.value
    const payload: IntelligenceLLMSaveRequest = {
      enabled: s.enabled,
      endpoint: s.endpoint,
      model: s.model,
      timeout_ms: s.timeout_ms,
      image_timeout_ms: s.image_timeout_ms,
      cache_ttl_seconds: s.cache_ttl_seconds,
      single_turn_mode: s.single_turn_mode,
      multi_turn_mode: s.multi_turn_mode,
      shadow_mode: s.shadow_mode,
      max_input_runes: s.max_input_runes,
      max_images: s.max_images,
      max_image_bytes: s.max_image_bytes,
      max_output_tokens: s.max_output_tokens,
      prompt: s.prompt,
      disable_sticky_reuse: !!s.disable_sticky_reuse,
    }
    if (apiKey.value.trim()) payload.api_key = apiKey.value.trim()
    settings.value = await saveIntelligenceLLMSettings(payload)
    apiKey.value = ''
    success.value = '已保存，当前实例立即生效'
  } catch (e: any) {
    error.value = e?.response?.data?.message || e?.message || '保存失败'
  } finally {
    saving.value = false
  }
}

function resetPrompt() {
  if (settings.value?.default_prompt) settings.value.prompt = settings.value.default_prompt
}

onMounted(() => {
  void load()
})
</script>
