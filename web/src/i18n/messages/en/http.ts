import type { TopicMessages } from '../http'

export const en: TopicMessages = {
  failed: (status: number) => `Request failed (HTTP ${status})`,
  network: 'Can\'t reach the server. Check your network or whether the backend is running.'
}
