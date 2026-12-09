import type { TopicMessages } from '../perm'

export const en: TopicMessages = {
  title: 'Feature permissions',
  note: 'Which features this API user can use, based on policy analysis and read-only probes',
  draftNote: 'Check which features this API user can use before saving',
  run: 'Check permissions',
  rerun: 'Check again',
  running: 'Checking…',
  notRun: 'Not checked yet. Click "Check permissions" to read policies and run read-only probes.',
  draftWait: 'Permissions are checked automatically after the connection test passes.',
  failed: 'Permission check failed',
  checkedAt: (when: string) => `Checked ${when}`,
  summary: (ok: number, missing: number, unknown: number) =>
    `${ok} available · ${missing} missing · ${unknown} undetermined`,
  status: { ok: 'Available', missing: 'Missing', unknown: 'Undetermined' } as Record<string, string>,
  category: { compute: 'Compute', network: 'Networking', storage: 'Storage', account: 'Account & billing' } as Record<string, string>,
  policy: {
    ok: 'Policies and the user\'s groups were read; results come from policy analysis, corrected by read-only probes.',
    partial: 'Policies were read but some information is missing; affected items are marked Undetermined.',
    unavailable: 'Policies could not be read, so results rely on read-only probes only; items the probes cannot cover are marked Undetermined.'
  } as Record<string, string>,
  groups: (names: string) => `Groups: ${names}`,
  details: 'Details',
  hide: 'Hide',
  colPerm: 'Permission',
  colRequire: 'Required verb and resource type',
  colSource: 'Basis',
  sourceProbe: (api: string) => `Read-only probe ${api}`,
  sourcePolicy: 'Policy statement',
  sourceNone: '—',
  fix: 'Policy statements that grant the missing permissions (add them to a policy in the root compartment):',
  fixLocation: 'Location: OCI Console navigation menu → Identity & Security → Identity → Policies, with the root compartment selected.',
  disclaimer: 'OCI has no API that reports a user\'s effective permissions; these results are inferred by this tool. Only items that are definitely missing are marked Missing.',
  cardMissing: (n: number) => `${n} permission${n === 1 ? '' : 's'} missing`,
  cardOk: 'All permissions present',
  cardUnknown: (n: number) => `${n} undetermined`,
  cardNone: 'Permissions not checked',
  cardTitle: (ok: number, missing: number, unknown: number, when: string) =>
    `Permission check: ${ok} available, ${missing} missing, ${unknown} undetermined (checked ${when})`,
  setup: {
    title: 'How to create an API key and set up permissions',
    note: 'For first-time setup',
    show: 'Show',
    hide: 'Hide',
    intro: 'An API key carries no permissions by itself. Permissions are granted by policies to the groups the IAM user belongs to: create a group, add the user to it, then write policies for that group.',
    stepsTitle: 'Steps',
    steps: [
      'In the OCI Console navigation menu, go to Identity & Security → Domains and select the Default domain. Under Groups, create a group (for example OCI Core). Under Users, create a dedicated user (or pick an existing one) and add it to the group.',
      "Open the user's details → API keys → Add API key → Generate API key pair, and download the private key. The configuration file preview shown afterwards (user, fingerprint, tenancy, region) can be pasted into “Paste OCI config” below.",
      'Go to Identity & Security → Identity → Policies, select the root compartment → Create Policy → turn on Show manual editor, and paste the statements below.'
    ],
    groupLabel: 'Group name',
    groupHint: 'If the user is not in the Default domain, write DomainName/GroupName, for example MyDomain/OCI Core.',
    policyTitle: 'Policy statements (click to copy)',
    purposeTitle: 'What each statement is for',
    colStatement: 'Statement',
    colPurpose: 'Purpose',
    purposes: [
      ['manage instance-family', 'Launch, terminate, start/stop and update instances; console connections'],
      ['manage virtual-network-family', 'Update security rules, replace ephemeral public IPs, IPv6, secondary VNICs'],
      ['manage volume-family', 'Resize boot volumes, change VPUs, attach/detach and delete volumes'],
      ['manage compute-capacity-reports', 'Capacity checks, capacity watch and hunt pre-checks'],
      ['read metrics', 'Monitoring metrics'],
      ['inspect limits / read resource-availability', 'Service limits and usage'],
      ['read usage-report', 'Billing and outbound traffic'],
      ['read audit-events', 'OCI cloud audit logs'],
      ['inspect policies / users / groups', 'Only used by the permission self-check to read policies and group memberships; optional']
    ] as [string, string][],
    notes: [
      'Use the manage verb. use does not include permissions such as launching and terminating instances (INSTANCE_CREATE / INSTANCE_DELETE), updating security lists (SECURITY_LIST_UPDATE) or creating IPv6 addresses (IPV6_CREATE); compute-capacity-reports permissions are granted only by manage.',
      'Omitting the last three inspect statements does not affect normal use, but the permission self-check cannot read policies and relies on read-only probes only, so most items show Undetermined.',
      'To restrict access to one compartment, replace in tenancy with in compartment <name>; compute-capacity-reports, limits, resource-availability and usage-report must stay in tenancy.',
      "Users in the Administrators group already have all permissions and need no policy; a dedicated user is recommended instead of an administrator's API key."
    ]
  }
}
