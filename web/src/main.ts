import { createApp } from 'vue'
import App from './App.vue'
import router, { resetAuthProbe } from './router'
import { useStore } from './store'
import { AUTH_REQUIRED_EVENT, isSessionAuthCode } from './api'
import './styles/base.css'

const app = createApp(App)

/**
 * 会话失效的统一出口。
 *
 * HTTP 层在收到会话级 401 时广播事件而不是直接跳转——路由不该被硬编码进
 * 网络层。这里是唯一决定"去哪"的地方。
 */
window.addEventListener(AUTH_REQUIRED_EVENT, (event) => {
  const code = (event as CustomEvent<{ code?: string }>).detail?.code
  if (!isSessionAuthCode(code)) return
  const { state, onSessionLost } = useStore()
  if (state.authed === false) return
  onSessionLost()
  resetAuthProbe()
  if (router.currentRoute.value.name !== 'login') {
    void router.push('/login')
  }
})

app.use(router).mount('#app')
