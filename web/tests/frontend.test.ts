import { FakeElement, FakeKeyboardEvent } from './setup-env'
import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { defineComponent, h, nextTick, ref, createApp } from 'vue'
import { isSessionAuthCode } from '@/api/http'
import { getLifecycleMeta, isTransitional, LIFECYCLE } from '@/lib/lifecycle'
import {
  mask,
  maskEmail,
  maskFingerprint,
  maskHostPort,
  maskIP,
  maskOCID
} from '@/lib/mask'
import { ocidTail, shortAd, sshUserFor, toAccount, toInstance, toQuota } from '@/lib/adapt'
import { cidrError, isWideOpenIngress, parsePorts } from '@/lib/securityRules'
import { isBillingDataStatus } from '@/lib/billing'
import { useOverlayStack } from '@/composables/useOverlayStack'
import type { AccountDTO, AccountQuotaDTO, InstanceDTO } from '@/api/types'

describe('isSessionAuthCode (401 re-auth scoping)', () => {
  it('treats missing or session-level codes as requiring session re-authentication', () => {
    assert.equal(isSessionAuthCode(undefined), true)
    assert.equal(isSessionAuthCode(''), true)
    assert.equal(isSessionAuthCode('unauthenticated'), true)
    assert.equal(isSessionAuthCode('session_expired'), true)
    assert.equal(isSessionAuthCode('totp_required'), true)
  })

  it('does NOT kick out active sessions on credential/TOTP verification errors', () => {
    assert.equal(isSessionAuthCode('invalid_credentials'), false)
    assert.equal(isSessionAuthCode('invalid_code'), false)
    assert.equal(isSessionAuthCode('code_reused'), false)
    assert.equal(isSessionAuthCode('danger_totp_invalid'), false)
    assert.equal(isSessionAuthCode('danger_totp_required'), false)
  })
})

describe('Lifecycle metadata & transitional safety', () => {
  it('marks CREATING_IMAGE, MOVING, and standard transitional states as transitional', () => {
    for (const state of ['PROVISIONING', 'STARTING', 'STOPPING', 'CREATING_IMAGE', 'MOVING', 'TERMINATING'] as const) {
      const meta = getLifecycleMeta(state)
      assert.equal(meta.transitional, true, `${state} should be transitional`)
      assert.equal(isTransitional(state), true)
      assert.equal(LIFECYCLE[state].transitional, true)
      assert.ok(meta.label.length > 0)
    }
  })

  it('marks steady states as non-transitional', () => {
    for (const state of ['RUNNING', 'STOPPED', 'TERMINATED'] as const) {
      assert.equal(getLifecycleMeta(state).transitional, false)
      assert.equal(isTransitional(state), false)
    }
  })

  it('returns a safe non-crashing fallback for unknown or empty OCI lifecycle states', () => {
    const unknown = getLifecycleMeta('FUTURE_OCI_STATE')
    assert.equal(unknown.transitional, false)
    assert.equal(unknown.solid, false)
    assert.equal(unknown.label, 'FUTURE_OCI_STATE')
    assert.equal((LIFECYCLE as Record<string, typeof unknown>)['FUTURE_OCI_STATE']?.label, 'FUTURE_OCI_STATE')

    const empty = getLifecycleMeta('')
    assert.equal(empty.transitional, false)
    assert.equal(empty.label, 'UNKNOWN')
  })
})

describe('Privacy masking utilities (lib/mask.ts)', () => {
  it('masks IPv4 and IPv6 while preserving network prefix and passing placeholders through', () => {
    assert.equal(maskIP('168.138.53.100'), '168.138.•.•')
    assert.equal(maskIP('2001:db8:85a3::8a2e:370:7334'), '2001:db8:••••')
    assert.equal(maskIP('—'), '—')
    assert.equal(maskIP(''), '')
    assert.equal(mask('未分配', 'ip'), '未分配')
    assert.equal(mask('Not assigned', 'ip'), 'Not assigned')
  })

  it('masks emails, OCIDs, fingerprints, and proxy host:port strings', () => {
    assert.equal(maskEmail('tok@example.com'), 't•••@example.com')
    assert.equal(maskOCID('ocid1.instance.oc1.ap-tokyo-1.aaaa1234wxyz'), 'ocid1.instance•••wxyz')
    assert.equal(maskFingerprint('de:mo:00:11:22:33:44:55'), 'de:mo:••••:55')
    assert.equal(maskHostPort('http://5.6.7.8:3128'), 'http://5.6.•.•:3128')
    assert.equal(maskHostPort('socks5://user:p@ss@proxy-a.example.net:1080'), 'socks5://user:p@ss@pr••••••••et:1080')
  })
})

describe('DTO adapters & security rule helpers', () => {
  it('adapts AccountDTO preserving full tenancyOcid, tail, tier, and quota', () => {
    const acctDto: AccountDTO = {
      id: 'acc-1',
      alias: 'Tokyo Main',
      code: 'TOK',
      colorIndex: 2,
      tenancyOcid: 'ocid1.tenancy.oc1..aaaaaaaaxxxxyzzzz',
      userOcid: 'ocid1.user.oc1..uuuu1234',
      fingerprint: 'aa:bb:cc:dd',
      defaultRegion: 'ap-tokyo-1',
      compartmentOcid: '',
      enabled: true,
      status: 'ok',
      statusMessage: '',
      lastCheckedAt: '2026-12-08T00:00:00Z',
      paymentModel: 'PAY_AS_YOU_GO',
      subscriptionState: 'ACTIVE',
      subscribedRegions: ['ap-tokyo-1', 'ap-osaka-1'],
      homeRegion: 'ap-tokyo-1',
      email: 'ops@example.com',
      createdAt: '2026-01-15T00:00:00Z',
      updatedAt: '2026-12-08T00:00:00Z'
    }
    const quotaDto: AccountQuotaDTO = {
      accountId: 'acc-1',
      region: 'ap-tokyo-1',
      fetchedAt: '2026-12-08T00:00:00Z',
      items: [
        { key: 'ocpu', name: 'standard-a1-core-regional-count', label: 'ARM OCPU', used: 2, limit: 100_000_000, known: true, unlimited: true },
        { key: 'memory', name: 'standard-a1-memory-regional-count', label: 'ARM Memory', used: 12, limit: 24, known: true },
        { key: 'block', name: 'total-free-storage-gb-regional', label: 'Block', used: 100, limit: 200, known: true }
      ]
    }

    const acct = toAccount(acctDto, quotaDto)
    assert.equal(acct.tenancyOcid, 'ocid1.tenancy.oc1..aaaaaaaaxxxxyzzzz')
    assert.equal(acct.tenancyTail, 'yzzzz')
    assert.equal(acct.tier, 'paid')
    assert.deepEqual(acct.regions, ['ap-tokyo-1', 'ap-osaka-1'])
    assert.equal(acct.quota.unlimited.ocpu, true)
    assert.equal(acct.quota.memUsed, 12)
    assert.equal(acct.quota.memLimit, 24)
    assert.equal(toQuota(undefined).ocpuLimit, 0)
  })

  it('adapts InstanceDTO with secondary IPs, AD shortener, and SSH user inference', () => {
    assert.equal(shortAd('Uocm:AP-TOKYO-1-AD-2'), 'AD-2')
    assert.equal(ocidTail('ocid1.instance.oc1.ap-tokyo-1.abcdef12345'), '12345')
    assert.equal(sshUserFor('Canonical Ubuntu 24.04'), 'ubuntu')
    assert.equal(sshUserFor('Debian 12'), 'debian')
    assert.equal(sshUserFor('Oracle Linux 9'), 'opc')

    const instDto: InstanceDTO = {
      id: 'ocid1.instance.oc1.ap-tokyo-1.demo98765',
      accountId: 'acc-1',
      region: 'ap-tokyo-1',
      compartmentId: 'ocid1.tenancy.oc1..demo',
      displayName: 'tok-web',
      availabilityDomain: 'Uocm:AP-TOKYO-1-AD-1',
      faultDomain: 'FAULT-DOMAIN-1',
      shape: 'VM.Standard.A1.Flex',
      ocpus: 2,
      memoryGb: 12,
      lifecycleState: 'CREATING_IMAGE',
      imageId: 'ocid1.image.oc1..img',
      imageOs: 'Canonical Ubuntu',
      publicIp: '203.0.113.10',
      privateIp: '10.0.0.10',
      ipv6: '2001:db8::1, 2001:db8::2',
      secondaryIpv4: '198.51.100.20',
      secondaryIpv6: '',
      vnicId: 'ocid1.vnic.oc1..v1',
      subnetId: 'ocid1.subnet.oc1..s1',
      bootVolumeId: 'ocid1.bootvolume.oc1..b1',
      bootVolumeGb: 50,
      bootVolumeVpus: 10,
      timeCreated: '2026-10-01T00:00:00Z',
      runningSince: null,
      note: 'prod',
      syncedAt: '2026-12-08T00:00:00Z',
      lastError: ''
    }
    const inst = toInstance(instDto)
    assert.equal(inst.state, 'CREATING_IMAGE')
    assert.equal(inst.ad, 'AD-1')
    assert.deepEqual(inst.ipv6, ['2001:db8::1', '2001:db8::2'])
    assert.deepEqual(inst.secondaryIpv4, ['198.51.100.20'])
    assert.equal(inst.sshUser, 'ubuntu')
  })

  it('validates CIDRs, port ranges, and wide-open ingress rules', () => {
    assert.equal(cidrError('0.0.0.0/0'), '')
    assert.equal(cidrError('::/0'), '')
    assert.ok(cidrError('999.1.1.1/24').length > 0)
    assert.deepEqual(parsePorts('443'), { min: 443, max: 443 })
    assert.deepEqual(parsePorts('8000-8080'), { min: 8000, max: 8080 })
    assert.equal(typeof parsePorts('8080-80'), 'string')
    assert.equal(isWideOpenIngress('ingress', 'all', '0.0.0.0/0', null), true)
    assert.equal(isWideOpenIngress('ingress', '6', '0.0.0.0/0', { min: 22, max: 22 }), false)
    assert.equal(isWideOpenIngress('egress', 'all', '0.0.0.0/0', null), false)
  })

  it('treats both ok and free billing egress statuses as successful data responses', () => {
    assert.equal(isBillingDataStatus('ok'), true)
    assert.equal(isBillingDataStatus('free'), true)
    assert.equal(isBillingDataStatus('no_permission'), false)
    assert.equal(isBillingDataStatus('disabled'), false)
    assert.equal(isBillingDataStatus('error'), false)
    assert.equal(isBillingDataStatus(undefined), false)
  })
})

describe('useOverlayStack (LIFO Escape & Tab focus trap)', () => {
  it('dispatches Escape strictly in LIFO order (ConfirmDialog over AppDrawer) and traps Tab focus', async () => {
    const drawerOpen = ref(true)
    const confirmOpen = ref(true)
    const events: string[] = []

    const drawerContainer = new FakeElement('DIV')
    const drawerBtn = drawerContainer.appendChild(new FakeElement('BUTTON'))

    const confirmContainer = new FakeElement('DIV')
    const confirmCancel = confirmContainer.appendChild(new FakeElement('BUTTON'))
    const confirmOk = confirmContainer.appendChild(new FakeElement('BUTTON'))

    const Harness = defineComponent({
      setup() {
        useOverlayStack({
          active: drawerOpen,
          onEscape: () => {
            events.push('drawer')
            drawerOpen.value = false
          },
          getContainer: () => drawerContainer as unknown as HTMLElement
        })
        useOverlayStack({
          active: confirmOpen,
          onEscape: () => {
            events.push('confirm')
            confirmOpen.value = false
          },
          getContainer: () => confirmContainer as unknown as HTMLElement
        })
        return () => h('div')
      }
    })

    const mountTarget = new FakeElement('DIV')
    const app = createApp(Harness)
    app.mount(mountTarget as unknown as Element)
    await nextTick()

    // Focus trap should cycle within topmost layer (confirmContainer), never escaping to drawerBtn
    drawerBtn.focus()
    window.dispatchEvent(new FakeKeyboardEvent('keydown', { key: 'Tab' }) as unknown as Event)
    assert.equal(document.activeElement, confirmCancel)

    confirmOk.focus()
    window.dispatchEvent(new FakeKeyboardEvent('keydown', { key: 'Tab' }) as unknown as Event)
    assert.equal(document.activeElement, confirmCancel)

    confirmCancel.focus()
    window.dispatchEvent(new FakeKeyboardEvent('keydown', { key: 'Tab', shiftKey: true }) as unknown as Event)
    assert.equal(document.activeElement, confirmOk)

    // First Escape must close ONLY the topmost ConfirmDialog, keeping AppDrawer open
    window.dispatchEvent(new FakeKeyboardEvent('keydown', { key: 'Escape' }) as unknown as Event)
    await nextTick()
    assert.deepEqual(events, ['confirm'])
    assert.equal(confirmOpen.value, false)
    assert.equal(drawerOpen.value, true)

    // Second Escape closes AppDrawer
    window.dispatchEvent(new FakeKeyboardEvent('keydown', { key: 'Escape' }) as unknown as Event)
    await nextTick()
    assert.deepEqual(events, ['confirm', 'drawer'])
    assert.equal(drawerOpen.value, false)

    app.unmount()
  })
})
