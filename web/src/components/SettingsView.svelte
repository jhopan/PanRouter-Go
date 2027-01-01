<script lang="ts">
  import {
    Check,
    Copy,
    Database,
    Download,
    Key,
    Loader2,
    Lock,
    RefreshCw,
    Save,
    Shield,
    Trash2,
    Upload,
    Zap
  } from 'lucide-svelte'
  import { api, type Settings } from '../api/client'
  import ModelHealthPanel from './settings/ModelHealthPanel.svelte'

  let {
    settings = {},
    onRefresh
  }: {
    settings: Settings
    onRefresh: () => void
  } = $props()

  let formData = $state<Settings>({})
  let agnesTriggerTokenInput = $state('')
  let clearAgnesTriggerToken = $state(false)
  let isSaving = $state(false)
  let resetProvider = $state('antigravity')
  let isResetting = $state(false)
  let isClearingAll = $state(false)

  $effect(() => {
    const { agnesTriggerToken: _drop, agnesTriggerTokenConfigured: _flag, ...rest } = settings
    formData = { ...rest }
    agnesTriggerTokenInput = ''
    clearAgnesTriggerToken = false
  })

  async function handleSave() {
    try {
      isSaving = true
      const payload: Settings = { ...formData }
      delete payload.agnesTriggerTokenConfigured
      const tok = agnesTriggerTokenInput.trim()
      if (tok) {
        payload.agnesTriggerToken = tok
      } else if (clearAgnesTriggerToken) {
        payload.agnesTriggerToken = ''
      } else {
        delete payload.agnesTriggerToken
      }
      await api.updateSettings(payload)
      agnesTriggerTokenInput = ''
      clearAgnesTriggerToken = false
      onRefresh()
      alert('System configuration and token savers updated successfully!')
    } catch (err) {
      alert(`Failed to save settings: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isSaving = false
    }
  }

  async function handleResetHealth() {
    try {
      isResetting = true
      await api.resetHealth(resetProvider)
      alert(`Health state and rate-limit locks for '${resetProvider}' have been reset.`)
    } catch (err) {
      alert(`Failed to reset health: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isResetting = false
    }
  }

  async function handleClearAllFlags() {
    if (!confirm('Clear every block flag on all connections (model locks, cooldowns, bans, verification flags, quota caches)? Credentials stay intact.')) return
    try {
      isClearingAll = true
      const res = await api.clearAllFlags()
      alert(`Cleared block flags on ${res.connections ?? 0} connections.`)
      onRefresh()
    } catch (err) {
      alert(`Failed to clear flags: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      isClearingAll = false
    }
  }
</script>

<div class="space-y-6">
  <!-- Page header -->
  <div class="flex flex-col sm:flex-row sm:items-end justify-between gap-4">
    <div class="space-y-1.5">
      <div class="flex items-center gap-2">
        <span class="font-code text-[10px] uppercase tracking-wider text-brand-500 px-2 py-0.5 rounded bg-brand-500/10 border border-brand-500/25 font-bold">
          System Control
        </span>
      </div>
      <h1 class="font-headline text-2xl sm:text-3xl font-bold text-text-main tracking-tight">
        Local Mode & Gateway Configuration
      </h1>
      <p class="font-body text-xs sm:text-sm text-text-muted max-w-2xl leading-relaxed">
        Manage persistent SQLite state, master auth credentials, and load routing algorithms.
      </p>
    </div>

    <button
      type="button"
      onclick={handleSave}
      disabled={isSaving}
      class="flex items-center gap-1.5 px-4 py-2 rounded-lg bg-brand-500 hover:bg-brand-600 text-white font-body text-xs font-bold shadow-md shadow-brand-500/25 transition cursor-pointer"
    >
      {#if isSaving}
        <Loader2 class="w-3.5 h-3.5 animate-spin" />
      {:else}
        <Save class="w-3.5 h-3.5" />
      {/if}
      <span>Save System State</span>
    </button>
  </div>

  <!-- 3 Main Configuration Cards (Stitch Design) -->
  <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
    <!-- Card 1: Runtime Storage -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl flex flex-col justify-between">
      <div class="space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <Database class="w-4 h-4 text-success" />
            <h3 class="font-headline text-sm font-bold text-text-main">Runtime Storage</h3>
          </div>
          <span class="font-code text-[10px] text-success bg-success/10 px-2 py-0.5 rounded border border-success/20">
            Server managed
          </span>
        </div>

        <div class="p-3 rounded-lg bg-bg border border-border space-y-1 font-code text-xs">
          <div class="text-[10px] text-text-muted uppercase">Default Database Location</div>
          <div class="text-info font-semibold">~/.panrouter/db/data.sqlite</div>
          <div class="text-[10px] text-text-subtle pt-1">SQLite WAL • Configurable with DB_PATH or DATA_DIR</div>
          <div class="text-[10px] text-text-subtle pt-1">No automatic versioned schema migration; initialize a fresh database from a compatible upstream schema.</div>
        </div>
      </div>

      <div class="flex items-center gap-2 pt-2">
        <button
          type="button"
          class="flex-1 flex items-center justify-center gap-1.5 py-2 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-body text-xs font-semibold border border-border transition cursor-pointer"
        >
          <Download class="w-3.5 h-3.5 text-info" />
          <span>Download Backup</span>
        </button>

        <button
          type="button"
          class="flex-1 flex items-center justify-center gap-1.5 py-2 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-body text-xs font-semibold border border-border transition cursor-pointer"
        >
          <Upload class="w-3.5 h-3.5 text-brand-400" />
          <span>Import Backup</span>
        </button>
      </div>
    </div>

    <!-- Card 2: Routing Strategy & Token Saver Engines -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl">
      <div class="flex items-center justify-between">
        <div class="flex items-center gap-2">
          <Zap class="w-4 h-4 text-brand-500" />
          <h3 class="font-headline text-sm font-bold text-text-main">Routing Strategy & Token Saver</h3>
        </div>
        <span class="font-code text-[10px] text-info bg-info/10 px-2 py-0.5 rounded border border-info/20">
          Active Engine
        </span>
      </div>

      <div class="space-y-3 font-body text-xs">
        <!-- RTK -->
        <div class="flex items-center justify-between p-3 rounded-lg bg-bg border border-border">
          <div>
            <div class="font-bold text-text-main flex items-center gap-1.5">
              <span>RTK Compression</span>
              <span class="text-[9px] px-1.5 py-0.2 rounded bg-success/15 text-success font-code">60-80% Savings</span>
            </div>
            <div class="text-[11px] text-text-muted">Filters repetitive CLI, build, and git output</div>
          </div>
          <input
            type="checkbox"
            checked={!!formData.rtkEnabled}
            onchange={(e) => (formData.rtkEnabled = e.currentTarget.checked)}
            class="w-4 h-4 accent-success cursor-pointer"
          />
        </div>

        <!-- Caveman -->
        <div class="flex items-center justify-between p-3 rounded-lg bg-bg border border-border">
          <div>
            <div class="font-bold text-text-main">Caveman Terse Output</div>
            <div class="text-[11px] text-text-muted">Instructs model to reply in concise, zero-filler language</div>
          </div>
          <input
            type="checkbox"
            checked={!!formData.cavemanEnabled}
            onchange={(e) => (formData.cavemanEnabled = e.currentTarget.checked)}
            class="w-4 h-4 accent-brand-500 cursor-pointer"
          />
        </div>

        <!-- Ponytail -->
        <div class="flex items-center justify-between p-3 rounded-lg bg-bg border border-border">
          <div>
            <div class="font-bold text-text-main">Ponytail Code Style</div>
            <div class="text-[11px] text-text-muted">Enforces pragmatic, minimal boilerplate code style</div>
          </div>
          <input
            type="checkbox"
            checked={!!formData.ponytailEnabled}
            onchange={(e) => (formData.ponytailEnabled = e.currentTarget.checked)}
            class="w-4 h-4 accent-brand-500 cursor-pointer"
          />
        </div>

        <!-- ADHD -->
        <div class="flex items-center justify-between p-3 rounded-lg bg-bg border border-border">
          <div>
            <div class="font-bold text-text-main">I have ADHD (Action-First)</div>
            <div class="text-[11px] text-text-muted">Action-first output: command/code first, bounded steps, no fluff</div>
          </div>
          <input
            type="checkbox"
            checked={!!formData.adhdEnabled}
            onchange={(e) => (formData.adhdEnabled = e.currentTarget.checked)}
            class="w-4 h-4 accent-brand-500 cursor-pointer"
          />
        </div>
      </div>
    </div>
  </div>

  <!-- Bottom Row: Security & Rate Limit Reset -->
  <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
    <!-- Security & Master Access -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl">
      <div class="flex items-center justify-between">
        <div class="flex items-center gap-2">
          <Shield class="w-4 h-4 text-info" />
          <h3 class="font-headline text-sm font-bold text-text-main">Security & Master Access</h3>
        </div>
        <div class="flex items-center gap-2 font-code text-xs">
          <span class="text-text-muted">Require Login:</span>
          <input
            type="checkbox"
            checked={!!formData.requireApiKey}
            onchange={(e) => (formData.requireApiKey = e.currentTarget.checked)}
            class="w-4 h-4 accent-brand-500 cursor-pointer"
          />
        </div>
      </div>

      <p class="font-body text-xs text-text-muted">
        When enabled, client requests to <code class="font-code text-info">/v1/chat/completions</code> must provide a valid Bearer token from the CLI & Remote Access table.
      </p>
    </div>

    <!-- Health & Rate Limit Cache Reset -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl">
      <div class="flex items-center gap-2">
        <RefreshCw class="w-4 h-4 text-brand-400" />
        <h3 class="font-headline text-sm font-bold text-text-main">Failover Health Cache Reset</h3>
      </div>

      <p class="font-body text-xs text-text-muted">
        If an upstream credential hit HTTP 429 and was placed in cooldown, clear its lockout state manually:
      </p>

      <div class="flex items-center gap-2">
        <select
          bind:value={resetProvider}
          class="flex-1 px-3 py-2 rounded-lg bg-bg border border-border font-code text-xs text-text-main focus:outline-none focus:border-brand-500"
        >
          <option value="antigravity">antigravity (Google AI)</option>
          <option value="freebuff">freebuff (Codebuff)</option>
          <option value="clinepass">clinepass</option>
          <option value="deepseek">deepseek</option>
          <option value="groq">groq</option>
        </select>

        <button
          type="button"
          onclick={handleResetHealth}
          disabled={isResetting}
          class="px-4 py-2 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-body text-xs font-bold flex items-center gap-1.5 transition cursor-pointer border border-border"
        >
          {#if isResetting}
            <Loader2 class="w-3.5 h-3.5 animate-spin text-info" />
          {:else}
            <Check class="w-3.5 h-3.5 text-success" />
          {/if}
          <span>Reset Cooldown</span>
        </button>
      </div>

      <button
        type="button"
        onclick={handleClearAllFlags}
        disabled={isClearingAll}
        title="Clear every model lock, cooldown, ban, verification flag and quota cache on all connections"
        class="w-full px-4 py-2 rounded-lg bg-red-500/10 hover:bg-red-500/20 text-red-500 font-body text-xs font-bold flex items-center justify-center gap-1.5 transition cursor-pointer border border-red-500/30"
      >
        {#if isClearingAll}
          <Loader2 class="w-3.5 h-3.5 animate-spin" />
        {:else}
          <Trash2 class="w-3.5 h-3.5" />
        {/if}
        <span>Clear all flags (all providers)</span>
      </button>
    </div>
    <!-- Agnes WARP Relay Cooldown -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl lg:col-span-2">
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-2">
          <Lock class="w-4 h-4 text-brand-500" />
          <h3 class="font-headline text-sm font-bold text-text-main">Agnes WARP Relay Cooldown (:3210)</h3>
        </div>
        <span
          class="font-code text-[10px] px-2 py-0.5 rounded border {settings.agnesTriggerTokenConfigured
            ? 'text-success bg-success/10 border-success/20'
            : 'text-text-muted bg-surface-2 border-border'}"
        >
          {settings.agnesTriggerTokenConfigured ? 'Token Configured' : 'Not Configured'}
        </span>
      </div>

      <p class="font-body text-xs text-text-muted">
        Bearer secret for <code class="font-code text-info">/v1/agnes/cooldown</code> on WARP relays. Stored write-only; leave blank to keep the existing token.
      </p>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div class="space-y-1.5">
          <label for="agnesTriggerTokenInput" class="block font-code text-[11px] uppercase text-text-muted">
            Agnes Trigger Token (min 32 chars)
          </label>
          <input
            id="agnesTriggerTokenInput"
            type="password"
            autocomplete="off"
            bind:value={agnesTriggerTokenInput}
            disabled={clearAgnesTriggerToken}
            placeholder={settings.agnesTriggerTokenConfigured
              ? 'Saved — enter new token to replace'
              : 'Paste AGNES_TRIGGER_TOKEN (or set via .env)'}
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border font-code text-xs text-text-main focus:outline-none focus:border-brand-500 disabled:opacity-50"
          />
          {#if settings.agnesTriggerTokenConfigured}
            <label class="flex items-center gap-2 text-[11px] text-text-muted cursor-pointer pt-1">
              <input
                type="checkbox"
                bind:checked={clearAgnesTriggerToken}
                class="w-3.5 h-3.5 accent-brand-500 cursor-pointer"
              />
              <span>Clear saved database token</span>
            </label>
          {/if}
        </div>

        <div class="space-y-1.5">
          <label for="agnesCooldownUrlInput" class="block font-code text-[11px] uppercase text-text-muted">
            Agnes Cooldown URL Override (optional)
          </label>
          <input
            id="agnesCooldownUrlInput"
            type="url"
            bind:value={formData.agnesCooldownUrl}
            placeholder="Auto-derived http://<tailscale-ip>:3210"
            class="w-full px-3 py-2 rounded-lg bg-bg border border-border font-code text-xs text-text-main focus:outline-none focus:border-brand-500"
          />
          <p class="text-[11px] text-text-subtle">
            Leave empty to use each Agnes relay pool's Tailscale IP on port 3210.
          </p>
        </div>
      </div>
    </div>

    <!-- Card 3: Model Health -->
    <div class="p-6 rounded-xl bg-surface border border-border space-y-4 shadow-xl lg:col-span-2">
      <div class="flex items-center gap-2">
        <span class="material-symbols-outlined text-[16px] text-brand-500">monitor_heart</span>
        <h3 class="font-headline text-sm font-bold text-text-main">Model Health</h3>
        <span class="font-code text-[10px] text-text-muted bg-surface-2 px-2 py-0.5 rounded border border-border">
          automatic
        </span>
      </div>
      <ModelHealthPanel />
    </div>
  </div>
</div>
