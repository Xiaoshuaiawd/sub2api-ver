import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import AccountIQTestModal from '../AccountIQTestModal.vue'

const { runAccountIQTest, getAccountIQReasoning, getAvailableModels } = vi.hoisted(() => ({
  runAccountIQTest: vi.fn(),
  getAccountIQReasoning: vi.fn(),
  getAvailableModels: vi.fn()
}))
vi.mock('@/api/admin/accountIQ', () => ({ runAccountIQTest, getAccountIQReasoning }))
vi.mock('@/api/admin/accounts', () => ({ getAvailableModels }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }) }))

enableAutoUnmount(afterEach)
beforeEach(() => {
  localStorage.clear()
  getAvailableModels.mockReset().mockResolvedValue([{ id: 'gpt-5.4' }])
  getAccountIQReasoning.mockReset().mockResolvedValue({
    supported_reasoning_levels: ['low', 'medium', 'high'],
    default_reasoning_level: 'medium'
  })
  runAccountIQTest.mockReset().mockResolvedValue({
    question_id: 'candy', kind: 'question', model: 'test-model', output: '21', correct: true, duration_ms: 350
  })
})

function open(accountId = 9, firstQuestion = { id: 'candy', title: 'Candy', kind: 'question' as const, prompt: 'How many candies?' }) {
  return mount(AccountIQTestModal, {
    props: {
      account: { id: accountId, name: 'Test account', platform: 'openai' },
      questions: [
        firstQuestion,
        { id: 'connection', title: 'Connectivity', kind: 'probe' },
        { id: 'modeltrace', title: 'ModelTrace', kind: 'modeltrace' }
      ]
    },
    global: { stubs: { BaseDialog: { template: '<section><slot/><slot name="footer"/></section>' } } }
  })
}

it('offers the three original test views and runs the selected one', async () => {
  const wrapper = open()
  expect(wrapper.get('[data-testid="mode-question"]').attributes('aria-pressed')).toBe('true')
  expect(wrapper.text()).toContain('How many candies?')
  await flushPromises()
  await wrapper.get('[data-testid="mode-probe"]').trigger('click')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'connection', 'gpt-5.4', 'medium', expect.any(AbortSignal))
  await flushPromises()
  await wrapper.get('[data-testid="mode-modeltrace"]').trigger('click')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'modeltrace', 'gpt-5.4', 'medium', expect.any(AbortSignal))
})

it('reopens a saved result for the same account only', async () => {
  const wrapper = open()
  await flushPromises()
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(wrapper.get('[data-testid="iq-answer"]').text()).toBe('21')
  const sameAccount = open()
  await sameAccount.get('[data-testid="open-records"]').trigger('click')
  await sameAccount.get('[data-testid="iq-history-entry"]').trigger('click')
  expect(sameAccount.get('[data-testid="iq-answer"]').text()).toBe('21')
  const otherAccount = open(10)
  await otherAccount.get('[data-testid="open-records"]').trigger('click')
  expect(otherAccount.find('[data-testid="iq-history-entry"]').exists()).toBe(false)
})

it('uses an image preview for the sanitized SVG and keeps the raw answer as text', async () => {
  runAccountIQTest.mockResolvedValueOnce({
    question_id: 'pelican', kind: 'question', model: 'test-model', duration_ms: 1000,
    output: '<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><circle cx="12" cy="12" r="10"/><script>alert(1)</script></svg>'
  })
  const wrapper = open(9, { id: 'pelican', title: 'Pelican', kind: 'question', prompt: 'Draw a pelican' })
  await flushPromises()
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  const preview = decodeURIComponent(wrapper.get('img').attributes('src'))
  expect(preview).toMatch(/^data:image\/svg\+xml/)
  expect(preview).toContain('<circle')
  expect(preview).not.toMatch(/onload|<script/)
  expect(wrapper.get('[data-testid="iq-answer"]').text()).toContain('<script>')
  expect(wrapper.find('script').exists()).toBe(false)
})


it('preselects the preferred available model and its advertised effort', async () => {
  getAvailableModels.mockResolvedValueOnce([{ id: 'gpt-5.4' }, { id: 'gpt-6-astra' }])
  getAccountIQReasoning.mockResolvedValueOnce({
    supported_reasoning_levels: ['low', 'high'],
    default_reasoning_level: 'high'
  })
  const wrapper = open()
  await flushPromises()
  expect(wrapper.get('#account-iq-model').text()).toContain('gpt-6-astra')
  expect(wrapper.get('#account-iq-effort').text()).toContain('high')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'candy', 'gpt-6-astra', 'high', expect.any(AbortSignal))
})

it('falls back to a text model and applies only the latest model capability response', async () => {
  getAvailableModels.mockResolvedValueOnce([{ id: 'gpt-image-2' }, { id: 'gpt-5.4' }, { id: 'gpt-5.6-sol' }])
  type Reasoning = { supported_reasoning_levels: string[]; default_reasoning_level: string }
  let resolveOlder!: (value: Reasoning) => void
  getAccountIQReasoning.mockReturnValueOnce(new Promise<Reasoning>(resolve => { resolveOlder = resolve }))
    .mockResolvedValueOnce({ supported_reasoning_levels: ['low', 'high'], default_reasoning_level: 'low' })

  const wrapper = open()
  await flushPromises()
  expect(wrapper.get('#account-iq-model').text()).toContain('gpt-5.4')
  expect(wrapper.get('button[type="submit"]').attributes('disabled')).toBeDefined()
  const priorRequest = getAccountIQReasoning.mock.calls[0][2] as AbortSignal
  const modelSelect = wrapper.findAllComponents({ name: 'Select' }).find(select => select.props('id') === 'account-iq-model')
  modelSelect!.vm.$emit('update:modelValue', 'gpt-5.6-sol')
  await flushPromises()
  expect(priorRequest.aborted).toBe(true)

  resolveOlder({ supported_reasoning_levels: ['medium'], default_reasoning_level: 'medium' })
  await flushPromises()
  expect(wrapper.get('#account-iq-effort').text()).toContain('low')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'candy', 'gpt-5.6-sol', 'low', expect.any(AbortSignal))
})
