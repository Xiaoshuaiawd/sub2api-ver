import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import AccountIQTestModal from '../AccountIQTestModal.vue'

const { runAccountIQTest } = vi.hoisted(() => ({ runAccountIQTest: vi.fn() }))
vi.mock('@/api/admin/accountIQ', () => ({ runAccountIQTest }))
vi.mock('@/api/admin/accounts', () => ({ getAvailableModels: vi.fn().mockResolvedValue([]) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }) }))

enableAutoUnmount(afterEach)
beforeEach(() => {
  localStorage.clear()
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
  await wrapper.get('[data-testid="mode-probe"]').trigger('click')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'connection', '', '', expect.any(AbortSignal))
  await flushPromises()
  await wrapper.get('[data-testid="mode-modeltrace"]').trigger('click')
  await wrapper.get('form').trigger('submit')
  expect(runAccountIQTest).toHaveBeenLastCalledWith(9, 'modeltrace', '', '', expect.any(AbortSignal))
})

it('reopens a saved result for the same account only', async () => {
  const wrapper = open()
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
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  const preview = decodeURIComponent(wrapper.get('img').attributes('src'))
  expect(preview).toMatch(/^data:image\/svg\+xml/)
  expect(preview).toContain('<circle')
  expect(preview).not.toMatch(/onload|<script/)
  expect(wrapper.get('[data-testid="iq-answer"]').text()).toContain('<script>')
  expect(wrapper.find('script').exists()).toBe(false)
})
