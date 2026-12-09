/** 登录页（首次设置、登录、绑定两步验证、输入验证码）与账号列表页。 */
const zh = {
  usernameRequired: '请填写用户名',
  passwordTooShort: '口令至少需要 10 个字符',
  passwordMismatch: '两次输入的口令不一致',
  credentialsRequired: '用户名或口令不能为空',
  totpEnabled: '两步验证已启用',
  codeReused: '该验证码已被使用，请等待验证器刷新出下一个',
  skippedTitle: '已跳过两步验证',
  skippedBody: '强烈建议稍后在「设置 → 账户安全」中完成绑定。',
  setupTitle: '首次设置',
  setupSub: '创建管理员账户。口令至少 10 个字符。',
  setupToken: '引导令牌（Setup Token）',
  setupTokenPlaceholder: '粘贴服务端日志或 data/setup.token 中的令牌',
  setupTokenHint: '公网监听或配置了 OCICORE_SETUP_TOKEN 时必填，用于防止首次设置被抢注。',
  setupTokenRequired: '请填写引导令牌',
  username: '用户名',
  password: '口令',
  passwordConfirm: '确认口令',
  creating: '创建中…',
  createAccount: '创建账户',
  signingIn: '登录中…',
  signIn: '登录',
  enrollTitle: '绑定两步验证',
  enrollSub: '用验证器应用扫描二维码，然后填写它显示的验证码。扫不了时可以手动录入下方密钥。',
  enrollQr: '两步验证绑定二维码',
  openInApp: '在本机验证器中打开',
  enrollLater: '稍后再绑定',
  totpTitle: '输入两步验证码',
  totpSub: '来自验证器应用的 6 位数字，填满自动提交'
}

export type TopicMessages = typeof zh
export { zh }
