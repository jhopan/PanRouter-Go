<script lang="ts">
  import { onMount } from 'svelte'
  import {
    AlertCircle,
    Check,
    Code2,
    Copy,
    ExternalLink,
    FolderKanban,
    HelpCircle,
    Key,
    Layers,
    Loader2,
    RefreshCw,
    Search,
    Shield,
    Terminal,
    Wrench,
    X,
    Zap
  } from 'lucide-svelte'
  import Card from '../lib/ui/Card.svelte'
  import { copyToClipboard } from '../lib/clipboard'
  import { api, type APIKey } from '../api/client'
  import HermesToolCard from './cli-tools/HermesToolCard.svelte'
  import CliToolConfigForm from './cli-tools/CliToolConfigForm.svelte'

  interface Props {
    apiKeys?: APIKey[]
    onRefresh?: () => void
  }

  let {
    apiKeys = [],
    onRefresh
  }: Props = $props()

  let statuses = $state<Record<string, { installed?: boolean; version?: string | null; hasPanRouter?: boolean } | null>>({})
  let isLoading = $state(true)
  let searchQuery = $state('')
  let activeCategory = $state<'all' | 'cli' | 'ide' | 'mitm'>('all')
  let copiedSnippetId = $state<string | null>(null)
  // Modal target for the tool-detail dialog. d8aa5ec3 dropped this declaration
  // while leaving ~20 references behind, so the template threw
  // "ReferenceError: selectedTool is not defined" and the view never rendered
  // past the loading state. tsc does not typecheck .svelte files and the svelte
  // compiler does not scope-check templates, so nothing in CI noticed.
  let selectedTool = $state<ToolItem | null>(null)
  let guideModel = $state('')

  // Claude Code specific settings
  let autoCompactWindow = $state<'default' | '100k' | '150k' | '180k'>('default')
  let enable1mContext = $state(false)
  // SSR fallback uses the Go default port 20130; live origin wins on mount.
  let localOrigin = $state(typeof window !== 'undefined' ? window.location.origin : 'http://localhost:20130')
  const ADAPTER_SUPPORTED_TOOLS = new Set([
    'claude',
    'codex',
    'opencode',
    'droid',
    'crush',
    'kilo',
    'cline',
  ])
  onMount(() => {
    if (typeof window !== 'undefined') {
      localOrigin = window.location.origin
    }
    loadStatuses()
  })

  // What the guide cards paste. With no key on the instance the snippet still
  // has to be shaped like a real config, so it carries an explicit
  // placeholder rather than an empty string (an empty apiKey makes pi treat
  // the provider as unauthenticated) and the card says why it is a placeholder.
  const API_KEY_PLACEHOLDER = '<your-panrouter-api-key>'
  let snippetApiKey = $derived(apiKeys[0]?.key || API_KEY_PLACEHOLDER)
  let noApiKey = $derived(!apiKeys[0]?.key)

  async function loadStatuses() {
    isLoading = true
    try {
      statuses = await api.getCliToolsStatuses()
    } finally {
      isLoading = false
    }
  }

  interface GuideStep {
    step: number
    title: string
    desc?: string
    value?: string
    copyable?: boolean
    type?: 'apiKeySelector' | 'modelSelector'
  }

  interface ToolNote {
    type: 'info' | 'warning' | 'error'
    text: string
  }

  interface ToolItem {
    id: string
    name: string
    category: 'cli' | 'ide' | 'mitm'
    description: string
    color: string
    image?: string
    icon?: string
    configType: 'env' | 'settings' | 'guide' | 'mitm'
    envVars?: Record<string, string>
    instructions?: string[]
    notes?: ToolNote[]
    guideSteps?: GuideStep[]
    codeBlock?: { language: string; code: string }
    docsUrl?: string
    defaultKey?: string
  }

  function replaceGuideVars(text: string): string {
    const base = localOrigin.endsWith('/v1') ? localOrigin : `${localOrigin}/v1`
    return text
      .replace(/\{\{baseUrl\}\}/g, base)
      .replace(/\{\{apiKey\}\}/g, snippetApiKey)
      .replace(/\{\{model\}\}/g, guideModel.trim() || 'provider/model-id')
  }

  let toolsCatalog: ToolItem[] = $derived.by(() => [
    {
      id: 'claude',
      name: 'Claude Code',
      category: 'cli',
      image: '/providers/claude.png',
      description: 'Anthropic Claude Code CLI research & coding agent',
      color: '#D97757',
      configType: 'env',
      envVars: {
        ANTHROPIC_BASE_URL: `${localOrigin}`,
        ANTHROPIC_API_KEY: 'sk-panrouter-local-token',
        ...(autoCompactWindow !== 'default'
          ? {
              CLAUDE_CODE_AUTO_COMPACT_WINDOW:
                autoCompactWindow === '100k'
                  ? '100000'
                  : autoCompactWindow === '150k'
                    ? '150000'
                    : '180000',
            }
          : {}),
      },
      instructions: [
        `Add to your shell profile (~/.zshrc or ~/.bashrc):`,
        `export ANTHROPIC_BASE_URL="${localOrigin}"`,
        `export ANTHROPIC_API_KEY="<your-api-key>"`,
        ...(autoCompactWindow !== 'default'
          ? [
              `export CLAUDE_CODE_AUTO_COMPACT_WINDOW="${
                autoCompactWindow === '100k'
                  ? '100000'
                  : autoCompactWindow === '150k'
                    ? '150000'
                    : '180000'
              }"`,
            ]
          : []),
        enable1mContext
          ? `Run 'claude --model claude-sonnet-4-6[1m]' (or append [1m] to any supported 1M context model).`
          : `Run 'claude' in any directory to start coding with panrouter-go routing.`,
      ],
    },
    {
      id: 'cursor',
      name: 'Cursor',
      category: 'ide',
      image: '/providers/cursor.png',
      description: 'Cursor AI Code Editor',
      color: '#3B82F6',
      configType: 'guide',
      notes: [
        { type: 'warning', text: 'Requires a Cursor Pro account to use this feature.' },
        { type: 'warning', text: 'Cursor routes requests through its own server, so a local endpoint is not supported. Enable Tunnel or a Cloud endpoint in Settings first.' },
      ],
      guideSteps: [
        { step: 1, title: 'Open Settings', desc: 'Go to Settings → Models' },
        { step: 2, title: 'Enable OpenAI API', desc: 'Enable the "OpenAI API key" option' },
        { step: 3, title: 'Base URL', value: '{{baseUrl}}', copyable: true },
        { step: 4, title: 'API Key', type: 'apiKeySelector' },
        { step: 5, title: 'Add Custom Model', desc: 'Click "View All Model" → "Add Custom Model"' },
        { step: 6, title: 'Select Model', type: 'modelSelector' },
      ],
    },
    {
      id: 'cline',
      name: 'Cline',
      category: 'ide',
      image: '/providers/cline.png',
      description: 'Autonomous coding agent extension for VS Code',
      color: '#F97316',
      configType: 'settings',
      instructions: [
        'Open Cline extension settings in VS Code.',
        'Select API Provider: "OpenAI Compatible".',
        `Set Base URL: ${localOrigin}/v1`,
        'Set API Key: enter your panrouter-go API Key.',
        'Set Model ID: choose any configured model or combo.',
      ],
    },
    {
      id: 'antigravity',
      name: 'Antigravity MITM',
      category: 'mitm',
      image: '/providers/antigravity.png',
      description: 'Google Antigravity IDE proxy & tool uncloaking',
      color: '#4285F4',
      configType: 'mitm',
      instructions: [
        'Antigravity MITM intercepts Google Cloud Code PA traffic transparently.',
        `Point HTTP_PROXY or system proxy to panrouter-go on port 20130.`,
        'All tools with _ide suffixes will be seamlessly uncloaked and routed to configured connections.',
      ],
    },
    {
      id: 'kiro',
      name: 'Kiro MITM',
      category: 'mitm',
      image: '/providers/kiro.png',
      description: 'Kiro AI IDE transparent request interception',
      color: '#A855F7',
      configType: 'mitm',
      instructions: [
        'Kiro MITM captures telemetry and auth token exchanges.',
        `Ensure Kiro network routing directs through panrouter-go gateway.`,
      ],
    },
    {
      id: 'codex',
      name: 'OpenAI Codex CLI',
      category: 'cli',
      image: '/providers/codex.png',
      description: 'Command line coding assistant and OpenAI client',
      color: '#10B981',
      configType: 'env',
      envVars: {
        OPENAI_BASE_URL: `${localOrigin}/v1`,
        OPENAI_API_KEY: 'sk-panrouter-local-token',
      },
      instructions: [
        `export OPENAI_BASE_URL="${localOrigin}/v1"`,
        `export OPENAI_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'copilot',
      name: 'GitHub Copilot',
      category: 'ide',
      image: '/providers/copilot.png',
      description: 'GitHub Copilot in VS Code via extension',
      color: '#1F6FEB',
      configType: 'guide',
      guideSteps: [
        { step: 1, title: 'Install Extension', desc: "In VS Code, open Extensions (Ctrl+Shift+X or Cmd+Shift+X), search for 'PanRouter for Github Copilot' and click Install." },
        { step: 2, title: 'Configure Server', desc: "Press Cmd+Shift+P (or Ctrl+Shift+P), run 'PanRouter: Configure Server', then enter your Server URL and API Key:", value: '{{baseUrl}}', copyable: true },
        { step: 3, title: 'Select Model in Copilot Chat', desc: "Open Copilot Chat, click the model picker at the bottom → 'Manage Models...' → check the PanRouter models to use." },
      ],
    },
    {
      id: 'droid',
      name: 'Factory Droid',
      category: 'cli',
      image: '/providers/droid.png',
      description: 'Factory Droid automated software engineering CLI',
      color: '#EC4899',
      configType: 'env',
      envVars: {
        DROID_BASE_URL: `${localOrigin}/v1`,
        DROID_API_KEY: 'sk-panrouter-local-token',
      },
      instructions: [
        `export DROID_BASE_URL="${localOrigin}/v1"`,
        `export DROID_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'devin',
      name: 'Devin CLI',
      category: 'cli',
      image: '/providers/devin-cli.png',
      description: 'Cognition Devin CLI — local binary called by the Devin CLI provider via ACP/stdio',
      color: '#6366F1',
      configType: 'guide',
      notes: [
        { type: 'info', text: 'This is a local dependency, not a routed CLI. The Devin CLI provider spawns `devin acp --agent-type summarizer` and relays its output.' },
        { type: 'warning', text: 'Install the Devin CLI and run `devin auth login` — without it, the provider returns a spawn error on first request.' },
      ],
      guideSteps: [
        { step: 1, title: 'Install Devin CLI', desc: 'Install via the official installer at cli.devin.ai.' },
        { step: 2, title: 'Authenticate', desc: 'Log in once so the binary stores its own credentials.' },
        { step: 3, title: 'Use the provider', desc: 'Pick any Devin CLI model under the Providers tab — no API key field needed.' },
      ],
      codeBlock: {
        language: 'bash',
        code: `# Install Devin CLI (see https://cli.devin.ai for options)
devin auth login

# Verify detection (optional)
devin --version`,
      },
    },
    {
      id: 'hermes',
      name: 'Hermes Agent',
      category: 'cli',
      image: '/providers/hermes.png',
      description: 'Hermes multi-step autonomous agent environment',
      color: '#F59E0B',
      configType: 'env',
      envVars: {
        HERMES_BASE_URL: `${localOrigin}/v1`,
        HERMES_API_KEY: 'sk-panrouter-local-token',
      },
      instructions: [
        `export HERMES_BASE_URL="${localOrigin}/v1"`,
        `export HERMES_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'openclaw',
      name: 'Open Claw',
      category: 'cli',
      image: '/providers/openclaw.png',
      description: 'Open-source web scraping and agentic tool caller',
      color: '#8B5CF6',
      configType: 'env',
      instructions: [
        `export OPENCLAW_ENDPOINT="${localOrigin}/v1"`,
        `export OPENCLAW_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'kilo',
      name: 'Kilo Code',
      category: 'cli',
      image: '/providers/kilocode.png',
      description: 'Lightweight terminal coding assistant',
      color: '#06B6D4',
      configType: 'env',
      instructions: [
        `export KILO_BASE_URL="${localOrigin}/v1"`,
        `export KILO_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'grok-build',
      name: 'Grok Build',
      category: 'cli',
      image: '/providers/grok-cli.png',
      description: 'xAI Grok build and reasoning terminal suite',
      color: '#E11D48',
      configType: 'env',
      instructions: [
        `export GROK_BASE_URL="${localOrigin}/v1"`,
        `export GROK_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'opencode',
      name: 'OpenCode',
      category: 'cli',
      image: '/providers/opencode.png',
      description: 'Open source AI code engine with native completions',
      color: '#22C55E',
      configType: 'env',
      instructions: [
        `export OPENCODE_BASE_URL="${localOrigin}/v1"`,
        `export OPENCODE_API_KEY="<your-api-key>"`,
      ],
    },
    {
      id: 'cowork',
      name: 'Claude Cowork',
      category: 'ide',
      image: '/providers/claude.png',
      description: 'Claude Desktop MCP server and multi-agent coordination',
      color: '#D97757',
      configType: 'settings',
      instructions: [
        'Add panrouter-go MCP servers to your claude_desktop_config.json.',
        `Point MCP endpoints to ${localOrigin}/v1.`,
      ],
    },
    {
      id: 'roo',
      name: 'Roo',
      category: 'ide',
      image: '/providers/roo.png',
      description: 'Roo AI Assistant',
      color: '#FF6B6B',
      configType: 'guide',
      guideSteps: [
        { step: 1, title: 'Open Settings', desc: 'Go to the Roo Settings panel' },
        { step: 2, title: 'Select Provider', desc: 'Choose API Provider → Ollama' },
        { step: 3, title: 'Base URL', value: '{{baseUrl}}', copyable: true },
        { step: 4, title: 'API Key', type: 'apiKeySelector' },
        { step: 5, title: 'Select Model', type: 'modelSelector' },
      ],
    },
    {
      id: 'continue',
      name: 'Continue',
      category: 'ide',
      image: '/providers/continue.png',
      description: 'Continue AI Assistant',
      color: '#7C3AED',
      configType: 'guide',
      guideSteps: [
        { step: 1, title: 'Open Config', desc: 'Open the Continue configuration file' },
        { step: 2, title: 'API Key', type: 'apiKeySelector' },
        { step: 3, title: 'Select Model', type: 'modelSelector' },
        { step: 4, title: 'Add Model Config', desc: 'Add the following configuration to your models array:' },
      ],
      codeBlock: {
        language: 'json',
        code: `{
  "apiBase": "{{baseUrl}}",
  "title": "{{model}}",
  "model": "{{model}}",
  "provider": "openai",
  "apiKey": "{{apiKey}}"
}`,
      },
    },
    {
      id: 'amp',
      name: 'Amp CLI',
      category: 'cli',
      image: '/providers/amp.png',
      color: '#F97316',
      description: 'Sourcegraph Amp coding assistant CLI',
      configType: 'guide',
      notes: [
        { type: 'info', text: 'Use PanRouter model aliases to keep Amp shorthand mappings stable across provider updates.' },
        { type: 'warning', text: 'Suggested shorthand examples: g25p → gemini/gemini-2.5-pro, g25f → gemini/gemini-2.5-flash, cs45 → cc/claude-sonnet-4-5-20250929.' },
      ],
      guideSteps: [
        { step: 1, title: 'Install Amp', desc: 'Install the Amp CLI using the package manager supported by your environment.' },
        { step: 2, title: 'API Key', type: 'apiKeySelector' },
        { step: 3, title: 'Base URL', value: '{{baseUrl}}', copyable: true },
        { step: 4, title: 'Select Model', type: 'modelSelector' },
        { step: 5, title: 'Add Shorthands', desc: 'Map Amp shorthand names such as g25p or cs45 to PanRouter aliases in your local config.' },
      ],
      codeBlock: {
        language: 'bash',
        code: `export OPENAI_API_KEY="{{apiKey}}"
export OPENAI_BASE_URL="{{baseUrl}}"
amp --model "{{model}}"
# Example shorthand aliases you can map locally:
# g25p -> gemini/gemini-2.5-pro
# cs45 -> cc/claude-sonnet-4-5-20250929`,
      },
    },
    {
      id: 'qwen',
      name: 'Qwen Code',
      category: 'cli',
      image: '/providers/qwen.png',
      color: '#10B981',
      description: 'Alibaba Qwen Code CLI — supports OpenAI, Anthropic & Gemini providers via PanRouter',
      configType: 'guide',
      notes: [
        { type: 'info', text: 'Qwen Code supports multiple provider types (openai, anthropic, gemini) via modelProviders in settings.json. PanRouter works as an OpenAI-compatible endpoint.' },
        { type: 'info', text: 'Any model available in PanRouter can be used — not just Qwen models. Select from Qwen, Claude, Gemini, GPT, and more.' },
        { type: 'warning', text: 'Config path: Linux/macOS ~/.qwen/settings.json • Windows %USERPROFILE%\\.qwen\\settings.json' },
        { type: 'error', text: 'Qwen OAuth free tier was discontinued on 2026-04-15. Use PanRouter with alicode/openrouter/anthropic/gemini providers instead.' },
      ],
      guideSteps: [
        { step: 1, title: 'Install Qwen Code', desc: 'npm install -g @qwen-code/qwen-code' },
        { step: 2, title: 'API Key', type: 'apiKeySelector' },
        { step: 3, title: 'Base URL', value: '{{baseUrl}}', copyable: true },
        { step: 4, title: 'Select Model', type: 'modelSelector' },
        { step: 5, title: 'Save Config', desc: 'Copy the JSON below to your ~/.qwen/settings.json file.' },
      ],
      codeBlock: {
        language: 'json',
        code: `{
  "security": {
    "auth": {
      "selectedType": "openai",
      "apiKey": "{{apiKey}}",
      "baseUrl": "{{baseUrl}}"
    }
  },
  "model": {
    "name": "{{model}}"
  }
}`,
      },
    },
    {
      id: 'deepseek-tui',
      name: 'DeepSeek TUI',
      category: 'cli',
      image: '/providers/deepseek-tui.png',
      color: '#4D6BFE',
      description: 'DeepSeek Terminal Coding Agent (Rust TUI)',
      configType: 'env',
      instructions: [
        `Configure ~/.deepseek/config.toml:`,
        `Set provider to "openai" mode with base_url = "${localOrigin}/v1"`,
      ],
    },
    {
      id: 'jcode',
      name: 'jcode',
      category: 'cli',
      image: '/providers/jcode.png',
      color: '#FF6B35',
      description: 'High-performance Rust-based coding agent harness',
      configType: 'env',
      instructions: [
        `export JCODE_PANROUTER_API_KEY="<your-api-key>"`,
        `Configure [[providers.panrouter]] with base_url = "${localOrigin}/v1"`,
      ],
    },
    {
      id: 'opendesign',
      name: 'OpenDesign',
      category: 'cli',
      image: '/providers/opendesign.png',
      color: '#7C3AED',
      description: 'OpenDesign — claude.ai/design open-sourced! Agent-native design skills pack',
      configType: 'guide',
      notes: [
        { type: 'info', text: "OpenDesign ships as a plugin/skills pack installed into Claude Code, Cursor, OpenAI Codex, Gemini CLI, or OpenCode. It inherits the host agent's model config, so once your host points at PanRouter, /opendesign design sessions route through PanRouter automatically — no extra env vars needed." },
        { type: 'info', text: 'Invoke with /opendesign <brief>. Covers decks, wireframes, interactive prototypes, design-system extraction, and brand systems, with a verifier subagent that checks output against the brief.' },
      ],
      guideSteps: [
        { step: 1, title: 'Install the plugin', desc: 'Pick your host below and run the matching install command from the matrix.' },
        { step: 2, title: 'No config needed', desc: 'OpenDesign runs inside your host agent and uses its model config. If the host already routes through PanRouter, /opendesign traffic does too.' },
        { step: 3, title: 'Start designing', desc: 'Invoke OpenDesign from your agent:', value: '/opendesign make a pitch deck for a seed-stage AI company, 10 slides', copyable: true },
      ],
      codeBlock: {
        language: 'bash',
        code: `# Claude Code
/plugin marketplace add manalkaff/opendesign
/plugin install opendesign@opendesign

# Cursor
/add-plugin opendesign

# OpenAI Codex CLI
/plugins   # search "opendesign" -> Install Plugin

# OpenAI Codex App
# Plugins sidebar -> OpenDesign (Design section) -> +

# Gemini CLI
gemini extensions install https://github.com/manalkaff/opendesign

# OpenCode
# Fetch and follow .opencode/INSTALL.md from the repo`,
      },
    },
    {
      id: 'pi',
      name: 'Pi',
      category: 'cli',
      image: '/providers/pi.png',
      color: '#111827',
      description: 'pi coding agent — point ~/.pi/agent/models.json at the panrouter-go gateway',
      configType: 'guide',
      instructions: [
        `Add a panrouter-go provider to ~/.pi/agent/models.json (Windows: %USERPROFILE%\\.pi\\agent\\models.json):`,
        `{"providers":{"panrouter":{"baseUrl":"${localOrigin}/v1","api":"openai-completions","apiKey":"${snippetApiKey}","models":[{"id":"kr/claude-sonnet-4.5","name":"panrouter kr/claude-sonnet-4.5","reasoning":true,"contextWindow":200000,"maxTokens":64000}]}}}`,
        noApiKey
          ? `No API key exists yet — open API Keys, create one, then reopen this card. Pasting the line as-is will send "<your-panrouter-api-key>" upstream and get 401.`
          : `Run 'pi', then /model to pick the model — models.json is re-read without a restart.`,
        `If the model does not show up, set "api" to "openai-responses"; the gateway serves both lanes.`,
        `List every routable id with: curl -s ${localOrigin}/v1/models -H "Authorization: Bearer ${snippetApiKey}"`,
      ],
    },
    {
      id: 'omp',
      name: 'Oh My Pi',
      category: 'cli',
      color: '#7C3AED',
      image: '/providers/omp.png',
      description: 'omp coding agent — register the gateway in ~/.omp/agent/models.yml',
      configType: 'guide',
      instructions: [
        `Add a panrouter-go provider to ~/.omp/agent/models.yml (profiles live in ~/.omp/profiles/<name>/agent/):`,
        `providers:\n  panrouter:\n    baseUrl: ${localOrigin}/v1\n    api: openai-completions\n    authHeader: true\n    apiKey: PANROUTER_API_KEY\n    disableStrictTools: true\n    discovery:\n      type: proxy\n    models:\n      - id: kr/claude-sonnet-4.5\n        name: panrouter kr/claude-sonnet-4.5\n        reasoning: true\n        contextWindow: 200000\n        maxTokens: 64000`,
        noApiKey
          ? `No API key exists yet — open API Keys, create one, then reopen this card; PANROUTER_API_KEY has to be set to that key before 'omp' can authenticate.`
          : `export PANROUTER_API_KEY="${snippetApiKey}" before starting 'omp' — the key is read from the environment first, and an unset variable is sent as its literal name.`,
        `Run 'omp', then /model to select the model. 'omp models' lists everything the gateway exposes.`,
        `Use api: openai-responses instead if a model does not stream correctly over Chat Completions.`,
      ],
    },
    {
      id: 'crush',
      name: 'Crush',
      category: 'cli',
      image: '/providers/crush.png',
      color: '#8B5CF6',
      description: 'Crush AI terminal agent — configure ~/.config/crush/crush.json',
      configType: 'guide',
      instructions: [
        `Add panrouter-go to your Crush config in ~/.config/crush/crush.json:`,
        `{"providers":{"panrouter":{"type":"openai-compat","base_url":"${localOrigin}/v1","api_key":"${snippetApiKey}","models":["claude-sonnet-4-6"]}}}`,
        noApiKey
          ? `No API key exists yet — create one in API Keys first, then update "api_key".`
          : `Point your active model to panrouter in crush.json or pass --provider panrouter on startup.`,
        `List available models: curl -s ${localOrigin}/v1/models -H "Authorization: Bearer ${snippetApiKey}"`,
      ],
    },
    {
      id: 'forge',
      name: 'Forge',
      category: 'cli',
      image: '/providers/forge.png',
      color: '#F97316',
      description: 'Forge AI coding CLI — configure ~/.forge/config.toml',
      configType: 'guide',
      instructions: [
        `Configure panrouter-go endpoint under the [openai] section in ~/.forge/config.toml:`,
        `[openai]\nbase_url = "${localOrigin}/v1"\napi_key = "${snippetApiKey}"`,
        noApiKey
          ? `No API key exists yet — create one in API Keys first, then update api_key.`
          : `Run 'forge' to start working with models routed through panrouter-go.`,
        `Optionally override model via --model flag or config.toml default_model setting.`,
      ],
    },
    {
      id: 'smelt',
      name: 'Smelt',
      category: 'cli',
      image: '/providers/smelt.svg',
      color: '#E11D48',
      description: 'Smelt terminal coding agent — configure ~/.smelt/config.json',
      configType: 'guide',
      instructions: [
        `Add panrouter-go gateway configuration to ~/.smelt/config.json:`,
        `{"baseUrl":"${localOrigin}/v1","apiKey":"${snippetApiKey}","_managedBy":"panrouter"}`,
        noApiKey
          ? `No API key exists yet — create one in API Keys first, then update "apiKey".`
          : `Launch 'smelt' in your workspace directory to begin.`,
        `Compatible with standard OpenAI completions and Responses endpoints.`,
      ],
    },
    {
      id: 'codewhale',
      name: 'CodeWhale',
      category: 'cli',
      image: '/providers/codewhale.svg',
      color: '#06B6D4',
      description: 'CodeWhale terminal developer suite — configure ~/.codewhale/config.toml',
      configType: 'guide',
      instructions: [
        `Add panrouter-go endpoint under [openai] in ~/.codewhale/config.toml:`,
        `[openai]\nbase_url = "${localOrigin}/v1"\napi_key = "${snippetApiKey}"`,
        noApiKey
          ? `No API key exists yet — create one in API Keys first, then update api_key.`
          : `Run 'codewhale' to begin terminal-assisted coding workflows.`,
        `Verify connection with: codewhale check`,
      ],
    },
  ])
  let filteredTools = $derived(
    toolsCatalog.filter((tool) => {
      const matchCategory = activeCategory === 'all' || tool.category === activeCategory
      const matchSearch =
        !searchQuery.trim() ||
        tool.name.toLowerCase().includes(searchQuery.toLowerCase()) ||
        tool.description.toLowerCase().includes(searchQuery.toLowerCase())
      return matchCategory && matchSearch
    })
  )

  let effectiveApiKey = $derived(apiKeys[0]?.key || '')

  function copyText(text: string, id: string) {
    copyToClipboard(text)
    copiedSnippetId = id
    setTimeout(() => {
      if (copiedSnippetId === id) copiedSnippetId = null
    }, 2000)
  }

  function getToolStatus(toolId: string) {
    const s = statuses[toolId]
    if (!s) {
      return { label: 'Guide', cls: 'bg-blue-500/10 text-blue-600 dark:text-blue-400 border-blue-500/20' }
    }
    if (s.installed) {
      if (s.hasPanRouter) {
        return { label: 'Connected', cls: 'bg-success/10 text-success border-success/20' }
      }
      return { label: 'Not configured', cls: 'bg-warning/10 text-warning border-warning/20' }
    }
    return { label: 'Not installed', cls: 'bg-surface-2 text-text-subtle border-border' }
  }
</script>

<div class="flex flex-col gap-6">
  <!-- PAGE HEADER & FILTERS -->
  <div class="flex flex-col sm:flex-row sm:items-center justify-between gap-4">
    <div class="space-y-1">
      <div class="flex items-center gap-2">
        <div class="p-2 rounded-lg bg-brand-500/10 text-brand-500">
          <Terminal class="w-5 h-5" />
        </div>
        <div>
          <h1 class="font-headline text-2xl sm:text-3xl font-bold text-text-main tracking-tight flex items-center gap-2">
            CLI & IDE Tools
          </h1>
          <p class="font-body text-xs sm:text-sm text-text-muted">
            Configure Cursor, Claude Code, Cline, and terminal agents to connect to panrouter-go
          </p>
        </div>
      </div>
    </div>

    <button
      type="button"
      onclick={loadStatuses}
      disabled={isLoading}
      class="flex items-center gap-1.5 px-3 py-2 rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main font-semibold text-xs border border-border transition cursor-pointer self-start sm:self-auto"
    >
      <RefreshCw class="w-3.5 h-3.5 {isLoading ? 'animate-spin text-brand-500' : 'text-text-muted'}" />
      <span>Scan Installed Tools</span>
    </button>
  </div>

  <!-- SEARCH & CATEGORY FILTER TABS -->
  <div class="flex flex-col sm:flex-row items-center justify-between gap-3">
    <!-- Category Tabs -->
    <div class="flex items-center gap-1.5 bg-surface-2 p-1 rounded-xl border border-border w-full sm:w-auto">
      <button
        type="button"
        onclick={() => (activeCategory = 'all')}
        class="flex-1 sm:flex-initial px-3 py-1.5 rounded-lg text-xs font-semibold transition cursor-pointer {activeCategory === 'all'
          ? 'bg-surface text-brand-500 shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        All Tools ({toolsCatalog.length})
      </button>
      <button
        type="button"
        onclick={() => (activeCategory = 'cli')}
        class="flex-1 sm:flex-initial px-3 py-1.5 rounded-lg text-xs font-semibold transition cursor-pointer {activeCategory === 'cli'
          ? 'bg-surface text-brand-500 shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        CLI Agents
      </button>
      <button
        type="button"
        onclick={() => (activeCategory = 'ide')}
        class="flex-1 sm:flex-initial px-3 py-1.5 rounded-lg text-xs font-semibold transition cursor-pointer {activeCategory === 'ide'
          ? 'bg-surface text-brand-500 shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        IDE & Editors
      </button>
      <button
        type="button"
        onclick={() => (activeCategory = 'mitm')}
        class="flex-1 sm:flex-initial px-3 py-1.5 rounded-lg text-xs font-semibold transition cursor-pointer {activeCategory === 'mitm'
          ? 'bg-surface text-brand-500 shadow-sm'
          : 'text-text-muted hover:text-text-main'}"
      >
        MITM Proxies
      </button>
    </div>

    <!-- Search Input -->
    <div class="relative w-full sm:w-64">
      <Search class="w-4 h-4 text-text-muted absolute left-3 top-1/2 -translate-y-1/2" />
      <input
        type="text"
        bind:value={searchQuery}
        placeholder="Filter tools..."
        class="w-full pl-9 pr-3 py-1.5 rounded-xl bg-surface-2 border border-border text-xs text-text-main focus:outline-none focus:border-brand-500"
      />
    </div>
  </div>

  <!-- TOOLS GRID -->
  <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3.5">
    {#each filteredTools as tool (tool.id)}
      {@const status = getToolStatus(tool.id)}
      <div
        role="button"
        tabindex="0"
        onclick={() => {
          guideModel = ''
          selectedTool = tool
        }}
        onkeydown={(e) => {
          if (e.key === 'Enter') {
            guideModel = ''
            selectedTool = tool
          }
        }}
        class="group p-4 rounded-xl bg-surface border border-border hover:border-brand-500/40 hover:shadow-lg transition cursor-pointer flex flex-col justify-between space-y-3"
      >
        <div class="space-y-2">
          <!-- Top Row: Icon, Name, Status Badge -->
          <div class="flex items-start justify-between gap-2">
            <div class="flex items-center gap-3">
              <div class="size-10 rounded-xl flex items-center justify-center shrink-0 overflow-hidden bg-surface-2 border border-border/50 p-1">
                {#if tool.image}
                  <img
                    src={tool.image}
                    alt=""
                    class="size-8 object-contain rounded-lg"
                    onerror={(e) => {
                      const img = e.currentTarget as HTMLElement
                      img.style.display = 'none'
                      const fallback = img.nextElementSibling as HTMLElement
                      if (fallback) fallback.style.display = 'flex'
                    }}
                    loading="lazy"
                    decoding="async"
                  />
                  <div
                    class="size-8 rounded-lg hidden items-center justify-center font-bold text-white text-xs shadow-sm"
                    style="background-color: {tool.color}"
                  >
                    {tool.name.slice(0, 2).toUpperCase()}
                  </div>
                {:else if tool.icon}
                  <span class="material-symbols-outlined text-[24px]" style="color: {tool.color}">
                    {tool.icon}
                  </span>
                {:else}
                  <div
                    class="size-8 rounded-lg flex items-center justify-center font-bold text-white text-xs shadow-sm"
                    style="background-color: {tool.color}"
                  >
                    {tool.name.slice(0, 2).toUpperCase()}
                  </div>
                {/if}
              </div>
              <div>
                <h3 class="font-bold text-sm text-text-main group-hover:text-brand-500 transition-colors">
                  {tool.name}
                </h3>
                <span class="text-[10px] font-mono text-text-subtle capitalize">
                  {tool.category} tool
                </span>
              </div>
            </div>

            <span class="text-[10px] font-semibold px-2 py-0.5 rounded border shrink-0 {status.cls}">
              {status.label}
            </span>
          </div>

          <p class="text-xs text-text-muted line-clamp-2 leading-relaxed">
            {tool.description}
          </p>
        </div>

        <div class="flex items-center justify-between pt-2 border-t border-border/40 text-xs">
          <span class="text-[11px] text-brand-500 font-semibold flex items-center gap-1">
            <span>Configure</span>
            <ExternalLink class="w-3 h-3" />
          </span>

          <span class="text-[10px] font-mono text-text-subtle">
            {tool.configType === 'env' ? 'Environment' : tool.configType === 'mitm' ? 'Transparent' : 'Settings UI'}
          </span>
        </div>
      </div>
    {/each}
  </div>
</div>

<!-- MODAL: Tool Configuration Detail -->
{#if selectedTool}
  {@const status = getToolStatus(selectedTool.id)}
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/75 backdrop-blur-sm p-4">
    <div class="w-full max-w-xl p-6 rounded-2xl bg-surface border border-border shadow-2xl space-y-5">
      <!-- Modal Header -->
      <div class="flex items-start justify-between pb-3 border-b border-border">
        <div class="flex items-center gap-3">
          <div class="size-12 rounded-xl flex items-center justify-center shrink-0 overflow-hidden bg-surface-2 border border-border/50 p-1.5">
            {#if selectedTool.image}
              <img
                src={selectedTool.image}
                alt=""
                class="size-9 object-contain rounded-lg"
                onerror={(e) => {
                  const img = e.currentTarget as HTMLElement
                  img.style.display = 'none'
                  const fallback = img.nextElementSibling as HTMLElement
                  if (fallback) fallback.style.display = 'flex'
                }}
                loading="lazy"
                decoding="async"
              />
              <div
                class="size-9 rounded-lg hidden items-center justify-center font-bold text-white text-sm shadow-sm"
                style="background-color: {selectedTool.color}"
              >
                {selectedTool.name.slice(0, 2).toUpperCase()}
              </div>
            {:else if selectedTool.icon}
              <span class="material-symbols-outlined text-[28px]" style="color: {selectedTool.color}">
                {selectedTool.icon}
              </span>
            {:else}
              <div
                class="size-9 rounded-lg flex items-center justify-center font-bold text-white text-sm shadow-sm"
                style="background-color: {selectedTool.color}"
              >
                {selectedTool.name.slice(0, 2).toUpperCase()}
              </div>
            {/if}
          </div>
          <div>
            <h3 class="text-base font-bold text-text-main flex items-center gap-2">
              <span>{selectedTool.name}</span>
              <span class="text-[10px] font-semibold px-2 py-0.5 rounded border {status.cls}">
                {status.label}
              </span>
            </h3>
            <p class="text-xs text-text-muted">{selectedTool.description}</p>
          </div>
        </div>

        <button
          type="button"
          onclick={() => (selectedTool = null)}
          class="text-text-muted hover:text-text-main cursor-pointer"
        >
          <X class="w-4 h-4" />
        </button>
      </div>

      <!-- Hermes has per-profile settings the generic env snippet cannot express. -->
      {#if selectedTool.id === 'hermes'}
        <HermesToolCard installed={!!statuses.hermes?.installed} {apiKeys} />
      {:else if ADAPTER_SUPPORTED_TOOLS.has(selectedTool.id)}
        <CliToolConfigForm
          toolId={selectedTool.id}
          toolName={selectedTool.name}
          {apiKeys}
          installed={!!statuses[selectedTool.id]?.installed}
          hasPanRouter={!!statuses[selectedTool.id]?.hasPanRouter}
          envVars={selectedTool.envVars}
          instructions={selectedTool.instructions}
          onStatusChange={loadStatuses}
        />
      {:else}
        {#if selectedTool.notes?.length}
          <div class="space-y-2">
            {#each selectedTool.notes as note}
              <div
                class="flex items-start gap-2.5 p-2.5 rounded-lg border text-xs {note.type === 'error'
                  ? 'bg-red-500/10 border-red-500/30 text-red-500'
                  : note.type === 'warning'
                    ? 'bg-amber-500/10 border-amber-500/30 text-amber-600 dark:text-amber-400'
                    : 'bg-blue-500/10 border-blue-500/30 text-blue-600 dark:text-blue-400'}"
              >
                <span class="material-symbols-outlined text-[16px] shrink-0">
                  {note.type === 'error' ? 'error' : note.type === 'warning' ? 'warning' : 'info'}
                </span>
                <p class="leading-relaxed">{note.text}</p>
              </div>
            {/each}
          </div>
        {/if}

        {#if selectedTool.guideSteps?.length}
          <div class="space-y-2">
            <span class="text-xs font-bold text-text-main">Setup Instructions</span>
            <div class="space-y-2 text-xs">
              {#each selectedTool.guideSteps as item (item.step)}
                <div class="flex items-start gap-2.5 p-2.5 rounded-lg bg-surface-2 border border-border/60">
                  <span
                    class="w-5 h-5 rounded-full text-white font-bold flex items-center justify-center text-[10px] shrink-0 mt-0.5"
                    style="background-color: {selectedTool.color}"
                  >
                    {item.step}
                  </span>
                  <div class="flex-1 min-w-0 space-y-1.5">
                    <p class="font-semibold text-text-main">{item.title}</p>
                    {#if item.desc}
                      <p class="text-text-muted leading-relaxed">{item.desc}</p>
                    {/if}
                    {#if item.type === 'apiKeySelector'}
                      <div class="flex items-center gap-2">
                        <code class="flex-1 px-2 py-1.5 rounded bg-bg border border-border font-mono truncate">
                          {snippetApiKey}
                        </code>
                        <button
                          type="button"
                          onclick={() => copyText(snippetApiKey, `step-key-${item.step}`)}
                          class="p-1.5 text-text-subtle hover:text-text-main cursor-pointer"
                          title="Copy API key"
                        >
                          {#if copiedSnippetId === `step-key-${item.step}`}
                            <Check class="w-3.5 h-3.5 text-success" />
                          {:else}
                            <Copy class="w-3.5 h-3.5" />
                          {/if}
                        </button>
                      </div>
                    {/if}
                    {#if item.type === 'modelSelector'}
                      <input
                        type="text"
                        bind:value={guideModel}
                        placeholder="provider/model-id"
                        class="w-full px-2 py-1.5 rounded bg-bg border border-border text-xs text-text-main focus:outline-none focus:border-brand-500 font-mono"
                      />
                    {/if}
                    {#if item.value}
                      <div class="flex items-center gap-2">
                        <code class="flex-1 px-2 py-1.5 rounded bg-bg border border-border font-mono truncate">
                          {replaceGuideVars(item.value)}
                        </code>
                        {#if item.copyable}
                          <button
                            type="button"
                            onclick={() => copyText(replaceGuideVars(item.value || ''), `step-${item.step}`)}
                            class="p-1.5 text-text-subtle hover:text-text-main cursor-pointer"
                            title="Copy"
                          >
                            {#if copiedSnippetId === `step-${item.step}`}
                              <Check class="w-3.5 h-3.5 text-success" />
                            {:else}
                              <Copy class="w-3.5 h-3.5" />
                            {/if}
                          </button>
                        {/if}
                      </div>
                    {/if}
                  </div>
                </div>
              {/each}
            </div>
          </div>

          {#if selectedTool.codeBlock}
            <div class="space-y-2">
              <div class="flex items-center justify-between">
                <span class="text-xs font-bold text-text-main uppercase tracking-wide">
                  {selectedTool.codeBlock.language}
                </span>
                <button
                  type="button"
                  onclick={() => copyText(replaceGuideVars(selectedTool?.codeBlock?.code || ''), 'codeblock')}
                  class="flex items-center gap-1 text-xs font-semibold text-brand-500 hover:opacity-80 cursor-pointer"
                >
                  {#if copiedSnippetId === 'codeblock'}
                    <Check class="w-3.5 h-3.5 text-success" />
                    <span>Copied!</span>
                  {:else}
                    <Copy class="w-3.5 h-3.5" />
                    <span>Copy</span>
                  {/if}
                </button>
              </div>
              <pre class="p-3 rounded-xl bg-bg border border-border overflow-x-auto"><code class="font-mono text-xs whitespace-pre">{replaceGuideVars(selectedTool.codeBlock.code)}</code></pre>
            </div>
          {/if}
        {/if}

        {#if !selectedTool.guideSteps?.length}
        <!-- Quick Copy Snippet (if env variables available) -->
        {#if selectedTool.envVars}
          <div class="space-y-2">
            <div class="flex items-center justify-between">
              <span class="text-xs font-bold text-text-main">One-Click Environment Setup</span>
              <button
                type="button"
                onclick={() => {
                  const lines = Object.entries(selectedTool?.envVars || {})
                    .map(([k, v]) => `export ${k}="${k.includes('KEY') ? snippetApiKey : v}"`)
                    .join('\n')
                  copyText(lines, 'all-env')
                }}
                class="flex items-center gap-1 text-xs font-semibold text-brand-500 hover:opacity-80 cursor-pointer"
              >
                {#if copiedSnippetId === 'all-env'}
                  <Check class="w-3.5 h-3.5 text-success" />
                  <span>Copied!</span>
                {:else}
                  <Copy class="w-3.5 h-3.5" />
                  <span>Copy Export Commands</span>
                {/if}
              </button>
            </div>

            <div class="p-3 rounded-xl bg-bg border border-border font-mono text-xs text-text-main space-y-1.5 select-all">
              {#each Object.entries(selectedTool.envVars) as [key, val]}
                <div class="flex items-center justify-between gap-2">
                  <span class="text-text-muted">export {key}="<span class="text-brand-400">{key.includes('KEY') ? snippetApiKey : val}</span>"</span>
                  <button
                    type="button"
                    onclick={() => copyText(`export ${key}="${key.includes('KEY') ? snippetApiKey : val}"`, key)}
                    class="p-1 text-text-subtle hover:text-text-main cursor-pointer"
                    title="Copy single variable"
                  >
                    {#if copiedSnippetId === key}
                      <Check class="w-3 h-3 text-success" />
                    {:else}
                      <Copy class="w-3 h-3" />
                    {/if}
                  </button>
                </div>
              {/each}
            </div>
          </div>
        {/if}

        <!-- Step-by-Step Instructions -->
        {#if selectedTool.instructions}
          <div class="space-y-2">
            <span class="text-xs font-bold text-text-main">Setup Instructions</span>
            <div class="space-y-2 text-xs">
              {#each selectedTool.instructions as step, idx}
                <div class="flex items-start gap-2.5 p-2.5 rounded-lg bg-surface-2 border border-border/60">
                  <span class="w-5 h-5 rounded-full bg-brand-500/10 text-brand-500 font-bold flex items-center justify-center text-[10px] shrink-0 mt-0.5">
                    {idx + 1}
                  </span>
                  <span class="text-text-muted leading-relaxed select-text flex-1">
                    {step}
                  </span>
                </div>
              {/each}
            </div>
          </div>
        {/if}
        {/if}
      {/if}

      <!-- Footer -->
      <div class="flex items-center justify-between pt-3 border-t border-border">
        <div class="flex items-center gap-1.5 text-xs text-text-subtle font-mono">
          <Key class="w-3.5 h-3.5 text-brand-500" />
          <span>Active Token: {noApiKey ? 'none created' : `${effectiveApiKey.slice(0, 10)}••••`}</span>
        </div>

        <button
          type="button"
          onclick={() => (selectedTool = null)}
          class="py-2 px-5 rounded-lg bg-brand-500 hover:bg-brand-600 text-white font-semibold text-xs transition cursor-pointer"
        >
          Done
        </button>
      </div>
    </div>
  </div>
{/if}
