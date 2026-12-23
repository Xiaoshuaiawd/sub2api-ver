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
}

export async function getIntelligenceLLMSettings(): Promise<IntelligenceLLMSettings> {
  return (await apiClient.get<IntelligenceLLMSettings>('/admin/settings/intelligence-llm')).data
}

export async function saveIntelligenceLLMSettings(
  value: IntelligenceLLMSaveRequest
): Promise<IntelligenceLLMSettings> {
  return (await apiClient.put<IntelligenceLLMSettings>('/admin/settings/intelligence-llm', value)).data
}
