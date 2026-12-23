import { apiClient } from '../client'

export interface IntelligenceLLMSettings {
  enabled: boolean
  endpoint: string
  api_key_configured: boolean
  api_key_preview?: string
  model: string
  timeout_ms: number
  image_timeout_ms: number
  cache_ttl_seconds: number
  single_turn_mode: 'always' | 'off'
  multi_turn_mode: 'all' | 'candidate' | 'off'
  shadow_mode: boolean
  max_input_runes: number
  max_images: number
  max_image_bytes: number
  max_output_tokens: number
  prompt: string
  default_prompt?: string
  disable_sticky_reuse?: boolean
}

export interface IntelligenceLLMSaveRequest {
  enabled: boolean
  endpoint: string
  api_key?: string
  model: string
  timeout_ms: number
  image_timeout_ms: number
  cache_ttl_seconds: number
  single_turn_mode: string
  multi_turn_mode: string
  shadow_mode: boolean
  max_input_runes: number
  max_images: number
  max_image_bytes: number
  max_output_tokens: number
  prompt: string
  disable_sticky_reuse?: boolean
}

export async function getIntelligenceLLMSettings(): Promise<IntelligenceLLMSettings> {
  return (await apiClient.get<IntelligenceLLMSettings>('/admin/settings/intelligence-llm')).data
}

export async function saveIntelligenceLLMSettings(
  value: IntelligenceLLMSaveRequest
): Promise<IntelligenceLLMSettings> {
  return (await apiClient.put<IntelligenceLLMSettings>('/admin/settings/intelligence-llm', value)).data
}


export interface IntelligenceLLMMetrics {
  started_at: string
  requests_total: number
  regex_matched_total: number
  regex_miss_total: number
  single_turn_total: number
  multi_turn_total: number
  image_requests_total: number
  image_only_total: number
  classifier_disabled_total: number
  classifier_skipped_total: number
  classifier_attempted_total: number
  shadow_total: number
  llm_cache_hits_total: number
  llm_calls_total: number
  llm_success_total: number
  llm_errors_total: number
  llm_timeouts_total: number
  llm_http_429_total: number
  llm_invalid_json_total: number
  llm_true_total: number
  llm_false_total: number
  llm_latency_count: number
  llm_latency_sum_ms: number
  llm_latency_max_ms: number
  llm_latency_buckets: Record<string, number>
  rule_hits: Record<string, number>
  llm_result_types: Record<string, number>
  llm_sticky_hits_total: number
  llm_shared_cache_errors_total: number
  llm_shared_lock_waits_total: number
  llm_shared_lock_fallbacks_total: number
}

export async function getIntelligenceLLMMetrics(): Promise<IntelligenceLLMMetrics> {
  return (await apiClient.get<IntelligenceLLMMetrics>('/admin/settings/intelligence-llm/metrics')).data
}
