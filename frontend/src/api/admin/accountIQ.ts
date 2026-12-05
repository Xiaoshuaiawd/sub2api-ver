import { apiClient } from '../client'

export interface AccountIQQuestion {
  id: string
  title: string
  kind: 'question' | 'probe' | 'modeltrace'
  prompt?: string
}

interface AccountIQSample {
  output: string
  model: string
  error?: string
}

export interface AccountIQResult extends AccountIQSample {
  question_id: string
  kind: AccountIQQuestion['kind']
  duration_ms: number
  correct?: boolean
  analysis?: { prediction: string; probability: number; used_outputs: number; candidates?: Array<{ model: string; probability: number }> }
  samples?: AccountIQSample[]
}

export async function getAccountIQTests(signal?: AbortSignal) {
  const { data } = await apiClient.get<{ enabled: boolean; questions: AccountIQQuestion[] }>('/admin/accounts/iq-tests', { signal })
  return data
}

export async function getAccountIQReasoning(id: number, model: string, signal: AbortSignal) {
  const { data } = await apiClient.get<{ supported_reasoning_levels: string[]; default_reasoning_level: string }>(
    `/admin/accounts/${id}/iq-test/reasoning`,
    { params: { model_id: model }, signal }
  )
  return data
}

export async function runAccountIQTest(id: number, question: string, model: string, effort: string, signal: AbortSignal) {
  const { data } = await apiClient.post<AccountIQResult>(`/admin/accounts/${id}/iq-test`, {
    question_id: question,
    model_id: model,
    reasoning_effort: effort
  }, { signal, timeout: 240000 })
  return data
}
