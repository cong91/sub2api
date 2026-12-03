import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'

const { createAccount, updateAccount } = vi.hoisted(() => ({
  createAccount: vi.fn(),
  updateAccount: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showWarning: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: createAccount,
      update: updateAccount,
      probeUpstreamBilling: vi.fn().mockResolvedValue({}),
      syncUpstreamModels: vi.fn().mockResolvedValue({ models: [], metadata: {} }),
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false })
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))
vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue([])
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'

// Keep the real shared Select and format field so clicks exercise the rendered UI.
const stubs = {
  BaseDialog: defineComponent({
    props: { show: Boolean },
    template: '<div v-if="show"><slot /><slot name="footer" /></div>'
  }),
  teleport: true,
  Icon: true,
  PlatformIcon: true,
  ConfirmDialog: true,
  OAuthAuthorizationFlow: true,
  ProxySelector: true,
  ProxyAdBanner: true,
  GroupSelector: true,
  ModelWhitelistSelector: true,
  QuotaLimitCard: true
}
const wrappers: VueWrapper[] = []
const selector = '[data-testid="openai-image-edit-format-select"]'

function account(extra: Record<string, unknown> = {}, overrides: Partial<Account> = {}): Account {
  return {
    id: 1,
    name: 'Synthetic image upstream',
    notes: '',
    platform: 'openai',
    type: 'apikey',
    credentials: { api_key: 'synthetic-test-key', base_url: 'https://images.example.test' },
    extra,
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false,
    ...overrides
  } as Account
}

function mountCreate() {
  const wrapper = mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: { stubs }
  })
  wrappers.push(wrapper)
  return wrapper
}

function mountEdit(value = account()) {
  const wrapper = mount(EditAccountModal, {
    props: { show: true, account: value, proxies: [], groups: [] },
    global: { stubs }
  })
  wrappers.push(wrapper)
  return wrapper
}

async function clickText(wrapper: VueWrapper, text: string) {
  const button = wrapper.findAll('button').find(candidate => candidate.text().includes(text))
  expect(button, `button ${text}`).toBeDefined()
  await button!.trigger('click')
}

async function openCreateApiKey(wrapper: VueWrapper) {
  await clickText(wrapper, 'OpenAI')
  await clickText(wrapper, 'API Key')
  await wrapper.get('form#create-account-form input[type="text"]').setValue('Synthetic image upstream')
  await wrapper.get('form#create-account-form input[type="password"]').setValue('synthetic-test-key')
}

async function chooseFormat(wrapper: VueWrapper, format: 'passthrough' | 'url_array') {
  await wrapper.get(`${selector} button`).trigger('click')
  const key = format === 'url_array' ? 'imageEditFormatUrlArray' : 'imageEditFormatPassthrough'
  const option = wrapper.findAll('[role="option"]').find(candidate => candidate.text().includes(key))
  expect(option).toBeDefined()
  await option!.trigger('click')
}

async function submit(wrapper: VueWrapper, mode: 'create' | 'edit') {
  await wrapper.get(`form#${mode}-account-form`).trigger('submit.prevent')
  await flushPromises()
}

beforeEach(() => {
  createAccount.mockReset().mockResolvedValue(account())
  updateAccount.mockReset().mockImplementation(async (_id, payload) => ({ ...account(), ...payload }))
})
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
})

describe('image edit format during save', () => {
  it.each(['create', 'edit'] as const)('disables and closes the selector while %s is in flight', async mode => {
    let resolveSave!: (value: Account) => void
    const pending = new Promise<Account>(resolve => { resolveSave = resolve })
    const wrapper = mode === 'create' ? mountCreate() : mountEdit()
    if (mode === 'create') {
      await openCreateApiKey(wrapper)
      createAccount.mockReturnValueOnce(pending)
    } else {
      updateAccount.mockReturnValueOnce(pending)
    }
    await wrapper.get(`${selector} button`).trigger('click')
    expect(wrapper.findAll('[role="option"]')).toHaveLength(2)
    await wrapper.get(`form#${mode}-account-form`).trigger('submit.prevent')
    await flushPromises()
    expect(wrapper.get(`${selector} button`).attributes('disabled')).toBeDefined()
    expect(wrapper.findAll('[role="option"]')).toHaveLength(0)
    resolveSave(account())
    await flushPromises()
    expect(wrapper.get(`${selector} button`).attributes('disabled')).toBeUndefined()
  })
})

describe('image edit format on account creation', () => {
  it('defaults to passthrough, offers only explicit formats, and saves the default', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    expect(wrapper.get(selector).text()).toContain('imageEditFormatPassthrough')
    await wrapper.get(`${selector} button`).trigger('click')
    expect(wrapper.findAll('[role="option"]').map(option => option.text())).toEqual([
      'admin.accounts.openai.imageEditFormatPassthrough',
      'admin.accounts.openai.imageEditFormatUrlArray'
    ])
    await wrapper.get(`${selector} button`).trigger('click')
    await submit(wrapper, 'create')
    expect(createAccount).toHaveBeenCalledTimes(1)
    expect(createAccount.mock.calls[0][0].extra.openai_image_edit_format).toBe('passthrough')
  })

  it('saves opt-in url_array alongside the other account settings', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    await wrapper.get('[data-testid="openai-images-url-to-b64-json-toggle"]').trigger('click')
    await wrapper.get('[data-testid="upstream-request-id-header"]').setValue('X-Synthetic-Request-ID')
    await chooseFormat(wrapper, 'url_array')
    await submit(wrapper, 'create')
    expect(createAccount.mock.calls[0][0].extra).toMatchObject({
      openai_image_edit_format: 'url_array',
      images_url_to_b64_json: true,
      upstream_request_id_header: 'X-Synthetic-Request-ID',
      openai_long_context_billing_enabled: false
    })
  })

  it('saves passthrough when the operator changes back before creation', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    await chooseFormat(wrapper, 'url_array')
    await chooseFormat(wrapper, 'passthrough')
    await submit(wrapper, 'create')
    expect(createAccount.mock.calls[0][0].extra.openai_image_edit_format).toBe('passthrough')
  })

  it('resets opt-in when reopening the create dialog', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    await chooseFormat(wrapper, 'url_array')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await openCreateApiKey(wrapper)
    expect(wrapper.get(selector).text()).toContain('imageEditFormatPassthrough')
  })

  it('resets opt-in when switching away from OpenAI and back', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    await chooseFormat(wrapper, 'url_array')
    await clickText(wrapper, 'Gemini')
    await openCreateApiKey(wrapper)
    expect(wrapper.get(selector).text()).toContain('imageEditFormatPassthrough')
  })

  it('does not change the chosen format when the upstream URL changes', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    const baseUrl = wrapper.get('input[placeholder="https://api.openai.com"]')
    await baseUrl.setValue('https://relay.example.test/v1')
    expect(wrapper.get(selector).text()).toContain('imageEditFormatPassthrough')
    await chooseFormat(wrapper, 'url_array')
    await baseUrl.setValue('https://api.openai.com')
    expect(wrapper.get(selector).text()).toContain('imageEditFormatUrlArray')
    await submit(wrapper, 'create')
    expect(createAccount.mock.calls[0][0].extra.openai_image_edit_format).toBe('url_array')
  })

  it('hides the selector and does not write the setting for other providers', async () => {
    const wrapper = mountCreate()
    await openCreateApiKey(wrapper)
    await chooseFormat(wrapper, 'url_array')
    await clickText(wrapper, 'Anthropic')
    await clickText(wrapper, 'admin.accounts.claudeConsole')
    expect(wrapper.find(selector).exists()).toBe(false)
    await wrapper.get('form#create-account-form input[type="password"]').setValue('synthetic-other-key')
    await submit(wrapper, 'create')
    expect(createAccount).toHaveBeenCalledTimes(1)
    expect(createAccount.mock.calls[0][0].extra ?? {}).not.toHaveProperty('openai_image_edit_format')
  })

  it('hides the selector for OpenAI OAuth', async () => {
    const wrapper = mountCreate()
    await clickText(wrapper, 'OpenAI')
    expect(wrapper.find(selector).exists()).toBe(false)
  })
})

describe('image edit format on account editing', () => {
  it('associates the control with its label, selected value, and format guidance', async () => {
    const wrapper = mountEdit()
    const trigger = wrapper.get(`${selector} button`)
    expect(wrapper.get('label[for="edit-openai-image-edit-format"]').text()).toBe('admin.accounts.openai.imageEditFormat')
    expect(trigger.attributes('id')).toBe('edit-openai-image-edit-format')
    expect(trigger.attributes('aria-describedby')).toBe('edit-openai-image-edit-format-hint')
    expect(wrapper.get('#edit-openai-image-edit-format-hint').text()).toBe('admin.accounts.openai.imageEditFormatDesc')
    expect(trigger.attributes('aria-label')).toContain('imageEditFormatPassthrough')
    await chooseFormat(wrapper, 'url_array')
    expect(trigger.attributes('aria-label')).toContain('imageEditFormatUrlArray')
  })

  it.each([
    [undefined, 'imageEditFormatPassthrough', 'passthrough'],
    ['passthrough', 'imageEditFormatPassthrough', 'passthrough'],
    ['url_array', 'imageEditFormatUrlArray', 'url_array']
  ])('loads %s and saves the selected format without detection', async (stored, label, saved) => {
    const wrapper = mountEdit(account(stored === undefined ? {} : { openai_image_edit_format: stored }))
    expect(wrapper.get(selector).text()).toContain(label)
    await submit(wrapper, 'edit')
    expect(updateAccount).toHaveBeenCalledTimes(1)
    expect(updateAccount.mock.calls[0][1].extra.openai_image_edit_format).toBe(saved)
  })

  it.each(['future_format', 42, { version: 2 }])('preserves an unsupported stored format %j on unrelated save', async stored => {
    const wrapper = mountEdit(account({ openai_image_edit_format: stored, synthetic_setting: 'keep' }))
    await wrapper.get('[data-tour="edit-account-form-name"]').setValue('Renamed')
    await submit(wrapper, 'edit')
    expect(updateAccount).toHaveBeenCalledTimes(1)
    expect(updateAccount.mock.calls[0][1].extra).toMatchObject({ openai_image_edit_format: stored, synthetic_setting: 'keep' })
    expect(wrapper.get(selector).text()).toContain('imageEditFormatUnknown')
  })

  it.each(['passthrough', 'url_array'] as const)('explicitly replaces an unsupported format with %s', async target => {
    const wrapper = mountEdit(account({ openai_image_edit_format: 'future_format' }))
    await chooseFormat(wrapper, target)
    await submit(wrapper, 'edit')
    expect(updateAccount.mock.calls[0][1].extra.openai_image_edit_format).toBe(target)
  })

  it.each(['passthrough', 'url_array'] as const)('changes to %s while preserving unrelated extra and credentials', async target => {
    const extra = {
      openai_image_edit_format: target === 'url_array' ? 'passthrough' : 'url_array',
      images_url_to_b64_json: true,
      openai_image_size_tiers: ['1K', '4K'],
      upstream_request_id_header: 'X-Existing-ID',
      quota_limit: 250,
      quota_used: 12,
      openai_responses_supported: false,
      openai_apikey_responses_websockets_v2_mode: 'ctx_pool',
      openai_apikey_responses_websockets_v2_enabled: true,
      synthetic_provider_metadata: { nested: ['preserve', 7], enabled: true }
    }
    const value = account(extra)
    const original = structuredClone(value)
    const wrapper = mountEdit(value)
    await chooseFormat(wrapper, target)
    await submit(wrapper, 'edit')
    expect(updateAccount).toHaveBeenCalledTimes(1)
    expect(updateAccount.mock.calls[0][0]).toBe(value.id)
    expect(updateAccount.mock.calls[0][1].extra).toMatchObject({ ...extra, openai_image_edit_format: target })
    expect(updateAccount.mock.calls[0][1].credentials).toMatchObject(value.credentials)
    expect(value).toEqual(original)
  })

  it('reloads the format when editing another account in the same dialog', async () => {
    const wrapper = mountEdit(account({ openai_image_edit_format: 'url_array' }))
    await wrapper.setProps({ account: account({}, { id: 2 }) })
    expect(wrapper.get(selector).text()).toContain('imageEditFormatPassthrough')
    await submit(wrapper, 'edit')
    expect(updateAccount.mock.calls[0][0]).toBe(2)
    expect(updateAccount.mock.calls[0][1].extra.openai_image_edit_format).toBe('passthrough')
  })

  it('preserves the stored format and other extra on an unrelated account edit', async () => {
    const extra = {
      openai_image_edit_format: 'url_array',
      images_url_to_b64_json: true,
      openai_image_size_tiers: ['2K'],
      quota_limit: 500,
      quota_used: 21,
      synthetic_provider_metadata: { values: [false, 'keep'], nested: { count: 2 } }
    }
    const wrapper = mountEdit(account(extra))
    await wrapper.get('[data-tour="edit-account-form-name"]').setValue('Renamed synthetic account')
    await submit(wrapper, 'edit')
    expect(updateAccount.mock.calls[0][1]).toMatchObject({ name: 'Renamed synthetic account', extra })
  })

  it('does not infer the format from an edited upstream URL', async () => {
    const wrapper = mountEdit(account({ openai_image_edit_format: 'url_array' }))
    await wrapper.get('input[placeholder="https://api.openai.com"]').setValue('https://api.openai.com')
    expect(wrapper.get(selector).text()).toContain('imageEditFormatUrlArray')
    await submit(wrapper, 'edit')
    expect(updateAccount.mock.calls[0][1].extra.openai_image_edit_format).toBe('url_array')
  })

  it.each([
    ['openai', 'oauth'],
    ['openai', 'setup-token'],
    ['anthropic', 'apikey'],
    ['gemini', 'apikey'],
    ['grok', 'apikey']
  ] as const)('hides the selector for %s %s', (platform, type) => {
    const wrapper = mountEdit(account({}, { platform, type }))
    expect(wrapper.find(selector).exists()).toBe(false)
  })
})
