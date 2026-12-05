<template>
  <BaseDialog :show="true" :title="t('admin.accounts.iqTest.title')" width="wide" @close="emit('close')">
    <form id="account-iq-test" class="space-y-4" @submit.prevent="start">
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ account.name }}</p>
      <div>
        <label for="account-iq-question" class="input-label">{{ t('admin.accounts.iqTest.question') }}</label>
        <select id="account-iq-question" v-model="question" class="input" :disabled="running">
          <option v-for="item in questions" :key="item.id" :value="item.id">{{ item.title }}</option>
        </select>
      </div>
      <div class="grid gap-4 sm:grid-cols-2">
        <div>
          <label for="account-iq-model" class="input-label">{{ t('admin.accounts.iqTest.model') }}</label>
          <input id="account-iq-model" v-model="model" list="account-iq-models" class="input"
            :placeholder="t('admin.accounts.iqTest.default')" :disabled="running" maxlength="160" />
          <datalist id="account-iq-models">
            <option v-for="item in models" :key="item.id" :value="item.id">{{ item.display_name }}</option>
          </datalist>
        </div>
        <div>
          <label for="account-iq-effort" class="input-label">{{ t('admin.accounts.iqTest.effort') }}</label>
          <select id="account-iq-effort" v-model="effort" class="input" :disabled="running">
            <option value="">{{ t('admin.accounts.iqTest.default') }}</option>
            <option v-for="item in efforts" :key="item" :value="item">{{ item }}</option>
          </select>
        </div>
      </div>
      <p v-if="running" class="text-sm text-gray-600 dark:text-gray-300" role="status">{{ t('admin.accounts.iqTest.running') }}</p>
      <p v-if="error || result?.error" class="text-sm text-red-600 dark:text-red-400" role="alert">{{ error || result?.error }}</p>
      <section v-if="result" class="space-y-3 rounded-xl border border-gray-200 p-4 dark:border-dark-600" aria-live="polite">
        <p class="break-words text-sm text-gray-700 dark:text-gray-200">{{ result.model }} · {{ (result.duration_ms / 1000).toFixed(1) }} s</p>
        <p v-if="result.correct != null" class="text-sm font-medium">
          {{ t(result.correct ? 'admin.accounts.iqTest.correct' : 'admin.accounts.iqTest.incorrect') }}
        </p>
        <p v-if="result.analysis" class="break-words text-sm">
          {{ t('admin.accounts.iqTest.fingerprint', {
            model: result.analysis.prediction,
            probability: (result.analysis.probability * 100).toFixed(1),
            count: result.analysis.used_outputs
          }) }}
        </p>
        <pre v-if="result.output" class="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-3 text-sm dark:bg-dark-900">{{ result.output }}</pre>
        <details v-for="(sample, index) in result.samples" :key="index" class="text-sm">
          <summary class="cursor-pointer break-words">{{ t('admin.accounts.iqTest.sample', { number: index + 1 }) }} · {{ sample.model }} {{ sample.error }}</summary>
          <pre class="mt-2 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-3 dark:bg-dark-900">{{ sample.output }}</pre>
        </details>
        <button v-if="result.output && result.question_id === 'pelican'" class="btn btn-secondary" type="button" @click="download">
          {{ t('admin.accounts.iqTest.download') }}
        </button>
      </section>
    </form>
    <template #footer>
      <button v-if="running" type="button" class="btn btn-secondary" @click="cancel">{{ t('common.cancel') }}</button>
      <button v-else type="submit" form="account-iq-test" class="btn btn-primary" :disabled="!question">{{ t('admin.accounts.iqTest.start') }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { getAvailableModels } from '@/api/admin/accounts'
import { runAccountIQTest } from '@/api/admin/accountIQ'
import type { AccountIQQuestion, AccountIQResult } from '@/api/admin/accountIQ'
import BaseDialog from '@/components/common/BaseDialog.vue'

const { t } = useI18n()
const props = defineProps<{ account: { id: number; name: string }; questions: AccountIQQuestion[] }>()
const emit = defineEmits<{ close: [] }>()
const question = ref(props.questions[0]?.id ?? '')
const model = ref('')
const effort = ref('')
const efforts = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra']
const models = shallowRef<Awaited<ReturnType<typeof getAvailableModels>>>([])
const result = shallowRef<AccountIQResult | null>(null)
const error = ref('')
const running = ref(false)
let controller: AbortController | undefined

onMounted(async () => {
  try {
    models.value = await getAvailableModels(props.account.id)
  } catch {
    // Manual model entry remains available when discovery fails.
  }
})

function cancel() {
  controller?.abort()
  controller = undefined
  running.value = false
}
onUnmounted(cancel)

async function start() {
  if (running.value || !question.value) return
  const request = new AbortController()
  controller = request
  running.value = true
  error.value = ''
  result.value = null
  try {
    const value = await runAccountIQTest(props.account.id, question.value, model.value, effort.value, request.signal)
    if (!request.signal.aborted) result.value = value
  } catch (cause) {
    if (!request.signal.aborted) {
      error.value = (cause as { message?: string })?.message || t('admin.accounts.iqTest.failed')
    }
  } finally {
    if (controller === request) cancel()
  }
}

function download() {
  if (!result.value?.output) return
  const url = URL.createObjectURL(new Blob([result.value.output], { type: 'text/plain;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = 'pelican-answer.txt'
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
</script>
