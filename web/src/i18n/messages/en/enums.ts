import type { TopicMessages } from '../enums'

export const en: TopicMessages = {
  lifecycle: {
    RUNNING: 'Running', STOPPED: 'Stopped', PROVISIONING: 'Provisioning', STARTING: 'Starting',
    STOPPING: 'Stopping', TERMINATING: 'Terminating', TERMINATED: 'Terminated',
    CREATING_IMAGE: 'Creating image', MOVING: 'Moving'
  },
  audit: {
    login: 'Sign in', logout: 'Sign out', setup: 'Initial setup',
    totp_verify: '2FA verification', totp_enable: 'Enable 2FA', totp_disable: 'Disable 2FA',
    change_password: 'Change password', sessions_revoke_all: 'Sign out all sessions',
    account_create: 'Add account', account_update: 'Edit account',
    account_rotate_key: 'Rotate API key', account_delete: 'Delete account',
    account_check_auto: 'Auto credential check',
    password_policy_update: 'Change password expiry',
    instance_start: 'Start', instance_softstop: 'Stop', instance_stop: 'Force stop',
    instance_softreset: 'Reboot', instance_reset: 'Force reboot',
    instance_rename: 'Rename', instance_reshape: 'Change shape', instance_replace_boot_volume: 'Replace boot volume',
    instance_attach_vnic: 'Attach VNIC', instance_detach_vnic: 'Detach VNIC',
    instance_terminate: 'Terminate instance', instance_launch: 'Create instance',
    instance_change_ip: 'Change public IP', instance_enable_ipv6: 'Enable IPv6', instance_add_ipv6: 'Add IPv6',
    instance_bind_reserved_ip: 'Bind reserved IP', instance_switch_ephemeral_ip: 'Switch to ephemeral IP', instance_unassign_ip: 'Unassign public IP',
    instance_create_private_ip: 'Add secondary private IP', instance_delete_private_ip: 'Delete secondary private IP',
    instance_remove_ipv6: 'Remove IPv6',
    boot_volume_update: 'Edit boot volume', boot_volume_detach: 'Detach boot volume', boot_volume_attach: 'Attach boot volume',
    volume_update: 'Edit block volume', volume_attach: 'Attach block volume', volume_detach: 'Detach block volume',
    volume_delete: 'Delete volume',
    reserved_ip_create: 'Create reserved IP', reserved_ip_unbind: 'Unbind reserved IP', reserved_ip_release: 'Release reserved IP',
    security_list_update: 'Edit security rules', network_ensure: 'Auto network setup',
    console_create: 'Create console connection', console_delete: 'Delete console connection',
    capacity_watch_create: 'Add capacity watch',
    hunt_create: 'Create hunt', hunt_delete: 'Delete hunt', hunt_pause: 'Pause hunt', hunt_resume: 'Resume hunt',
    settings_update: 'Change settings',
    channel_create: 'Add notification channel', channel_update: 'Edit notification channel',
    channel_delete: 'Delete notification channel'
  },
  auditBulk: 'Bulk action'
}
