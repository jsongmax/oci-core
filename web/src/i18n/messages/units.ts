/** 计数单位：「3 个卷」/「3 volumes」。英文要分单复数，所以都是函数。 */
const zh = {
  vcn: (n: number) => `${n} 个 VCN`,
  publicIp: (n: number) => `${n} 个公网 IP`,
  prefix: (n: number) => `${n} 个前缀`,
  volume: (n: number) => `${n} 个卷`,
  subnet: (n: number) => `${n} 个子网`,
  bootVolume: (n: number) => `${n} 个引导卷`,
  instance: (n: number) => `${n} 台`
}

export type TopicMessages = typeof zh
export { zh }
