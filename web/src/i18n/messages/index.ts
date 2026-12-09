/**
 * 字典入口：默认同步打入 zh-CN，en 走按需动态分包，避免首屏同时下载双倍全量词典。
 */
export { zh, type Messages } from './zh'
export const loadEnMessages = () => import('./en').then(m => m.en)
