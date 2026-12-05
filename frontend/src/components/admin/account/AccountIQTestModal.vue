<template>
  <BaseDialog :show="true" :title="t('admin.accounts.iqTest.title')" width="full" @close="emit('close')">
    <form id="account-iq-test" class="space-y-5" @submit.prevent="start">
      <div class="flex items-center gap-3 rounded-xl border border-amber-200 bg-amber-50/70 p-3 dark:border-amber-800/60 dark:bg-amber-950/20">
        <span class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg bg-amber-500 text-white">
          <Icon name="brain" size="md" />
        </span>
        <div class="min-w-0">
          <p class="break-words font-semibold text-gray-900 dark:text-gray-100">{{ account.name }}</p>
          <p class="text-xs text-gray-600 dark:text-gray-400">{{ account.platform }} · {{ t('admin.accounts.iqTest.subtitle') }}</p>
        </div>
      </div>

      <div class="inline-flex max-w-full flex-wrap gap-1 rounded-lg border border-gray-200 bg-gray-50 p-1 dark:border-dark-600 dark:bg-dark-800"
        role="group" :aria-label="t('admin.accounts.iqTest.question')">
        <button v-for="item in modes" :key="item" type="button" :data-testid="'mode-' + item"
          :aria-pressed="mode === item" :disabled="running"
          class="rounded-md px-4 py-2 text-sm font-medium transition-colors disabled:opacity-60"
          :class="mode === item ? 'bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300' : 'text-gray-600 hover:text-gray-900 dark:text-gray-400 dark:hover:text-gray-200'"
          @click="selectMode(item)">
          {{ t('admin.accounts.iqTest.modes.' + item) }}
        </button>
      </div>

      <p v-if="mode !== 'question'" class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.accounts.iqTest.intro.' + mode) }}</p>
      <div class="grid grid-cols-1 gap-4"
        :class="mode === 'question' ? 'lg:grid-cols-[minmax(0,1fr)_280px]' : 'max-w-2xl'">
        <div v-if="mode === 'question'" class="space-y-3">
          <div>
            <label for="account-iq-question" class="input-label">{{ t('admin.accounts.iqTest.question') }}</label>
            <Select id="account-iq-question" v-model="questionId" :options="questionOptions"
              :aria-label="t('admin.accounts.iqTest.question')" :disabled="running" />
          </div>
          <div v-if="question?.prompt">
            <h4 class="input-label">{{ t('admin.accounts.iqTest.prompt') }}</h4>
            <p class="max-h-44 overflow-auto whitespace-pre-wrap rounded-lg border border-gray-200 bg-gray-50 p-3 text-sm text-gray-800 dark:border-dark-600 dark:bg-dark-900 dark:text-gray-200">{{ question.prompt }}</p>
          </div>
        </div>
        <div class="grid content-start gap-3" :class="{ 'sm:grid-cols-2': mode !== 'question' }">
          <div>
            <label for="account-iq-model" class="input-label">{{ t('admin.accounts.iqTest.model') }}</label>
            <Select id="account-iq-model" v-model="model" :options="modelOptions" searchable creatable
              :aria-label="t('admin.accounts.iqTest.model')" :disabled="running" />
          </div>
          <div>
            <label for="account-iq-effort" class="input-label">{{ t('admin.accounts.iqTest.effort') }}</label>
            <Select id="account-iq-effort" v-model="effort" :options="effortOptions"
              :aria-label="t('admin.accounts.iqTest.effort')" :disabled="running || loadingReasoning || !reasoningLevels.length" />
          </div>
        </div>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-gray-200 pb-2 dark:border-dark-600">
        <div class="flex gap-2" role="group" :aria-label="t('admin.accounts.iqTest.results')">
          <button type="button" :aria-pressed="!showHistory" class="rounded-md px-3 py-1.5 text-sm font-medium"
            :class="!showHistory ? activeClass : idleClass" @click="showHistory = false">{{ t('admin.accounts.iqTest.results') }}</button>
          <button type="button" :aria-pressed="showHistory" data-testid="open-records" class="rounded-md px-3 py-1.5 text-sm font-medium"
            :class="showHistory ? activeClass : idleClass" @click="showHistory = true">
            {{ t('admin.accounts.iqTest.history') }}<span v-if="history.length" class="ml-1">({{ history.length }})</span>
          </button>
        </div>
        <span v-if="running" class="flex items-center gap-1.5 text-sm text-primary-700 dark:text-primary-300" role="status">
          <Icon name="refresh" size="sm" class="animate-spin motion-reduce:animate-none" />
          {{ t('admin.accounts.iqTest.running') }}
        </span>
      </div>

      <p v-if="saveFailed" class="text-sm text-amber-700 dark:text-amber-300" role="status">{{ t('admin.accounts.iqTest.saveFailed') }}</p>
      <div v-if="showHistory" class="space-y-2">
        <p v-if="!history.length" :class="emptyClass">{{ t('admin.accounts.iqTest.noHistory') }}</p>
        <button v-for="record in history" :key="record.id" type="button" :disabled="running" data-testid="iq-history-entry"
          class="flex w-full flex-wrap items-center justify-between gap-2 rounded-lg border border-gray-200 px-4 py-3 text-left text-sm hover:bg-primary-50 disabled:opacity-60 dark:border-dark-600 dark:hover:bg-primary-900/20"
          @click="openRecord(record)">
          <span class="min-w-0 break-words font-medium">{{ record.title }} · {{ record.result.model }}</span>
          <span class="text-xs text-gray-600 dark:text-gray-400">{{ formatTime(record.savedAt) }}</span>
        </button>
      </div>
      <div v-else class="space-y-3" aria-live="polite">
        <p v-if="error" class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-800 dark:bg-red-950/20 dark:text-red-300" role="alert">{{ error }}</p>
        <p v-if="!record && !running && !error" :class="emptyClass">{{ t('admin.accounts.iqTest.empty') }}</p>
        <article v-if="record" class="overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-dark-600 dark:bg-dark-800">
          <header class="flex flex-wrap items-center justify-between gap-2 border-b border-gray-200 px-4 py-3 dark:border-dark-600">
            <h4 class="break-words text-sm font-semibold">{{ record.title }}</h4>
            <div class="flex items-center gap-2">
              <span class="rounded-full px-2.5 py-1 text-xs font-medium" :class="verdictClass">{{ verdict }}</span>
              <button v-if="record.result.output" type="button" class="rounded-md p-1.5 text-gray-500 hover:bg-gray-100 dark:hover:bg-dark-700"
                :title="t('admin.accounts.iqTest.download')" :aria-label="t('admin.accounts.iqTest.download')" @click="download(record.result.output)">
                <Icon name="download" size="sm" />
              </button>
            </div>
          </header>
          <div class="space-y-3 px-4 py-3">
            <p class="break-words text-xs text-gray-600 dark:text-gray-400">
              {{ record.result.model }} · {{ record.effort || t('admin.accounts.iqTest.default') }} · {{ formatTime(record.savedAt) }} · {{ (record.result.duration_ms / 1000).toFixed(1) }} s
            </p>
            <p v-if="record.result.error" class="text-sm text-red-700 dark:text-red-300">{{ record.result.error }}</p>
            <template v-if="record.result.analysis">
              <p class="text-sm font-medium">{{ fingerprint }}</p>
              <p class="text-xs text-gray-600 dark:text-gray-400">{{ t('admin.accounts.iqTest.fingerprintNote') }}</p>
              <div v-for="candidate in record.result.analysis.candidates?.slice(0, 5)" :key="candidate.model" class="space-y-1 text-xs">
                <div class="flex justify-between gap-3"><span>{{ candidate.model }}</span><span>{{ percent(candidate.probability) }}%</span></div>
                <div class="h-1.5 overflow-hidden rounded bg-gray-100 dark:bg-dark-700">
                  <div class="h-full bg-primary-500" :style="{ width: percent(candidate.probability) + '%' }" />
                </div>
              </div>
            </template>
            <div v-if="svgPreview" class="flex max-h-96 justify-center rounded-lg border border-gray-200 bg-white p-3 dark:border-dark-600">
              <img :src="svgPreview" :alt="t('admin.accounts.iqTest.preview')" class="max-h-80 max-w-full object-contain" />
            </div>
            <pre v-if="record.result.output" data-testid="iq-answer" :class="outputClass">{{ record.result.output }}</pre>
            <details v-for="(sample, index) in record.result.samples" :key="index" class="rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600">
              <summary class="cursor-pointer break-words">{{ t('admin.accounts.iqTest.sample', { number: index + 1 }) }} · {{ sample.model }} {{ sample.error }}</summary>
              <pre v-if="sample.output" :class="outputClass + ' mt-2'">{{ sample.output }}</pre>
            </details>
          </div>
        </article>
      </div>
    </form>

    <template #footer>
      <button type="button" class="btn btn-secondary" @click="running ? cancel() : emit('close')">
        {{ t(running ? 'common.cancel' : 'common.close') }}
      </button>
      <button type="submit" form="account-iq-test" class="btn btn-primary flex items-center gap-2" :disabled="!canStart">
        <Icon name="play" size="sm" />
        {{ t(mode === 'modeltrace' ? 'admin.accounts.iqTest.startFingerprint' : 'admin.accounts.iqTest.start') }}
      </button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getAvailableModels } from '@/api/admin/accounts'
import { getAccountIQReasoning, runAccountIQTest } from '@/api/admin/accountIQ'
import type { AccountIQQuestion, AccountIQResult } from '@/api/admin/accountIQ'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import { Icon } from '@/components/icons'
import { sanitizeSvg } from '@/utils/sanitize'

type Mode = AccountIQQuestion['kind']

interface TestRecord {
  id: string
  title: string
  effort: string
  savedAt: number
  result: AccountIQResult
}

const { t, locale } = useI18n()
const props = defineProps<{ account: { id: number; name: string; platform: string }; questions: AccountIQQuestion[] }>()
const emit = defineEmits<{ close: [] }>()
const allModes: Mode[] = ['question', 'probe', 'modeltrace']
const modes = computed(() => allModes.filter(item => props.questions.some(question => question.kind === item)))
const mode = ref<Mode>(modes.value[0] ?? 'question')
const questionsInMode = computed(() => props.questions.filter(question => question.kind === mode.value))
const questionId = ref(questionsInMode.value[0]?.id ?? '')
const question = computed(() => questionsInMode.value.find(item => item.id === questionId.value))
const questionOptions = computed(() => questionsInMode.value.map(item => ({ value: item.id, label: item.title })))
const model = ref('')
const effort = ref('')
const models = shallowRef<Awaited<ReturnType<typeof getAvailableModels>>>([])
const preferredModel = computed(() => props.account.platform === 'anthropic' ? 'claude-opus-5-5' : 'gpt-6-astra')
const modelOptions = computed(() => models.value.map(item => ({ value: item.id, label: item.display_name || item.id })))
const reasoningLevels = ref<string[]>([])
const loadingReasoning = ref(false)
const effortOptions = computed(() => [
  { value: '', label: t(loadingReasoning.value ? 'common.loading' : 'admin.accounts.iqTest.default') },
  ...reasoningLevels.value.map(value => ({ value, label: value }))
])

const activeClass = 'bg-primary-100 text-primary-700 dark:bg-primary-900/40 dark:text-primary-300'
const idleClass = 'text-gray-600 hover:text-gray-900 dark:text-gray-400 dark:hover:text-gray-200'
const emptyClass = 'rounded-lg border border-dashed border-gray-300 p-9 text-center text-sm text-gray-600 dark:border-dark-600 dark:text-gray-400'
const outputClass = 'max-h-52 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-gray-950 p-3 text-sm text-gray-100'
const error = ref('')
const running = ref(false)
const canStart = computed(() => !running.value && !loadingReasoning.value && Boolean(question.value && model.value.trim()))
const showHistory = ref(false)
const saveFailed = ref(false)
const record = shallowRef<TestRecord | null>(null)
const storageKey = 'sub2api-account-iq-tests:' + props.account.id
const records = shallowRef<TestRecord[]>([])
const history = computed(() => records.value.filter(item => item.result.kind === mode.value))
let controller: AbortController | undefined

const percent = (value: number) => (Math.max(0, Math.min(1, value)) * 100).toFixed(1)
const formatTime = (time: number) => new Date(time).toLocaleString(locale.value)
const fingerprint = computed(() => {
  const analysis = record.value?.result.analysis
  if (!analysis) return ''
  return t('admin.accounts.iqTest.fingerprint', {
    model: analysis.prediction, probability: percent(analysis.probability), count: analysis.used_outputs
  })
})
const verdict = computed(() => {
  const result = record.value?.result
  if (!result) return ''
  const label = result.error ? 'failed' : result.correct === false ? 'incorrect' : result.correct === true ? 'correct' : 'completed'
  return t('admin.accounts.iqTest.' + label)
})
const verdictClass = computed(() => {
  if (record.value?.result.error) return 'bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-300'
  if (record.value?.result.correct === false) return 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200'
  return 'bg-emerald-100 text-emerald-800 dark:bg-emerald-900/40 dark:text-emerald-200'
})
const svgPreview = computed(() => {
  if (record.value?.result.question_id !== 'pelican') return ''
  const svg = record.value.result.output.match(/<svg\b[^>]*>[\s\S]*?<\/svg>/i)?.[0]
  if (!svg) return ''
  const sanitized = sanitizeSvg(svg)
  return sanitized ? 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(sanitized) : ''
})

let mounted = true
onMounted(async () => {
  try {
    const stored = JSON.parse(localStorage.getItem(storageKey) || '[]')
    if (Array.isArray(stored)) records.value = stored.filter(item => item?.result && Number.isFinite(item.savedAt))
  } catch {
    saveFailed.value = true
  }
  try {
    const discovered = await getAvailableModels(props.account.id)
    if (!mounted) return
    models.value = discovered.filter(item => item.id.trim() && !item.id.includes('*') && !/^gpt-image-/i.test(item.id))
  } catch {
    // Model aliases can still be entered manually in the picker.
  }
  if (mounted && !model.value) {
    model.value = models.value.find(item => item.id === preferredModel.value)?.id
      ?? models.value[0]?.id ?? preferredModel.value
  }
})

watch(model, async (selection, _, onCleanup) => {
  effort.value = ''
  reasoningLevels.value = []
  const modelID = selection.trim()
  loadingReasoning.value = Boolean(modelID)
  if (!modelID) return

  const request = new AbortController()
  onCleanup(() => request.abort())
  try {
    const result = await getAccountIQReasoning(props.account.id, modelID, request.signal)
    if (request.signal.aborted) return
    reasoningLevels.value = result.supported_reasoning_levels
    effort.value = reasoningLevels.value.includes(result.default_reasoning_level)
      ? result.default_reasoning_level
      : reasoningLevels.value[0] ?? ''
  } catch {
    // Use the provider default when the model's supported levels are unavailable.
  } finally {
    if (!request.signal.aborted) loadingReasoning.value = false
  }
}, { flush: 'sync' })

function selectMode(next: Mode) {
  if (mode.value === next) return
  mode.value = next
  questionId.value = questionsInMode.value[0]?.id ?? ''
  record.value = null
  error.value = ''
  showHistory.value = false
}

watch(() => props.questions, () => {
  if (!modes.value.includes(mode.value) && modes.value[0]) selectMode(modes.value[0])
  if (!question.value) questionId.value = questionsInMode.value[0]?.id ?? ''
})

function openRecord(item: TestRecord) {
  record.value = item
  error.value = ''
  showHistory.value = false
}

function cancel() {
  controller?.abort()
  controller = undefined
  running.value = false
}
onUnmounted(() => {
  mounted = false
  cancel()
})

async function start() {
  const item = question.value
  if (!item || !canStart.value) return
  const request = new AbortController()
  controller = request
  running.value = true
  error.value = ''
  record.value = null
  showHistory.value = false
  try {
    const result = await runAccountIQTest(props.account.id, item.id, model.value, effort.value, request.signal)
    if (request.signal.aborted) return
    const savedAt = Date.now()
    const finished = { id: item.id + '-' + savedAt, title: item.title, effort: effort.value, savedAt, result }
    record.value = finished
    records.value = [finished, ...records.value].slice(0, 12)
    try {
      localStorage.setItem(storageKey, JSON.stringify(records.value))
      saveFailed.value = false
    } catch {
      saveFailed.value = true
    }
  } catch (cause) {
    if (!request.signal.aborted) error.value = (cause as { message?: string })?.message || t('admin.accounts.iqTest.failed')
  } finally {
    if (controller === request) cancel()
  }
}

function download(output: string) {
  const url = URL.createObjectURL(new Blob([output], { type: 'text/plain;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = (record.value?.result.question_id || 'iq-test') + '-answer.txt'
  link.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}
</script>
