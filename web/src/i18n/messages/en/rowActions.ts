import type { TopicMessages } from '../rowActions'

export const en: TopicMessages = {
  forceRebootTitle: (name: string) => `Force reboot ${name}`,
  forceRebootBody: 'Like pulling the power and restarting: unsaved data is lost and the file system may need a check.',
  forceReboot: 'Force reboot',
  sshCopied: 'SSH command copied',
  changeIpTitle: (name: string) => `Change public IP of ${name}`,
  changeIpBody: (ip: string) =>
    `The current IP ${ip} can't be recovered afterwards, open SSH sessions will drop, and DNS records must be updated by hand.`,
  changeIp: 'Change IP',
  changeIpFailed: 'Couldn\'t change IP',
  terminateTitle: (name: string) => `Terminate ${name}`,
  terminateBody: 'This immediately destroys the instance and its attached boot volume.',
  instanceName: 'instance name',
  lossInstance: 'The instance and all of its system data',
  lossBoot: (name: string, gb: number) => `${name}-boot (${gb} GB boot volume)`,
  lossIp: (ip: string) => `Ephemeral public IP ${ip}`,
  terminatePermanently: 'Terminate permanently',
  start: 'Start',
  stop: 'Stop',
  softReboot: 'Reboot',
  copySsh: (user: string) => `Copy SSH command (${user}@)`,
  noPublicIp: 'No public IP',
  copySshLabel: 'Copy SSH command',
  moreActions: 'More actions',
  viewDetails: 'View details',
  changeShape: 'Change shape',
  willReboot: 'reboots',
  changePublicIp: 'Change public IP',
  detachBoot: 'Detach boot volume',
  terminate: 'Terminate',
  disabledInSettings: 'disabled in settings'
}
