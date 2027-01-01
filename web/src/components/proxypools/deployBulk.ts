export interface CloudflareDeployEntry {
  accountId: string
  apiToken: string
  projectName?: string
}

export interface TokenDeployEntry {
  token: string
  projectName?: string
}

export interface DenoDeployEntry {
  token: string
  orgDomain: string
  projectName?: string
}

export function splitPipeValues(raw: string): string[] {
  return raw
    .split('|')
    .map((part) => part.trim())
    .filter((part) => part.length > 0)
}

function sanitizeDeploySlug(name: string, fallback: string): string {
  const cleaned = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
  return cleaned || fallback
}

export function numberedDeployName(
  baseName: string,
  index: number,
  total: number,
  defaultBase: string,
): string | undefined {
  const trimmed = baseName.trim()
  if (total <= 1) {
    return trimmed || undefined
  }
  const slug = sanitizeDeploySlug(trimmed || defaultBase, defaultBase)
  return `${index + 1}-${slug}`
}

export function buildCloudflareDeployBatch(
  accountIdRaw: string,
  apiTokenRaw: string,
  projectNameRaw: string,
): { entries: CloudflareDeployEntry[]; error: string | null } {
  const accountIds = splitPipeValues(accountIdRaw)
  const apiTokens = splitPipeValues(apiTokenRaw)
  if (accountIds.length === 0 || apiTokens.length === 0) {
    return { entries: [], error: null }
  }
  if (accountIds.length > 1 && apiTokens.length > 1 && accountIds.length !== apiTokens.length) {
    return {
      entries: [],
      error: `Jumlah Account ID (${accountIds.length}) dan API Token (${apiTokens.length}) tidak cocok — samakan jumlahnya atau isi 1 saja untuk dipakai bersama.`,
    }
  }
  const total = Math.max(accountIds.length, apiTokens.length)
  const entries: CloudflareDeployEntry[] = []
  for (let i = 0; i < total; i++) {
    entries.push({
      accountId: accountIds.length === 1 ? accountIds[0] : accountIds[i],
      apiToken: apiTokens.length === 1 ? apiTokens[0] : apiTokens[i],
      projectName: numberedDeployName(projectNameRaw, i, total, 'cloudflare-relay'),
    })
  }
  return { entries, error: null }
}

export function buildTokenDeployBatch(
  tokenRaw: string,
  projectNameRaw: string,
  defaultBase: string,
): TokenDeployEntry[] {
  const tokens = splitPipeValues(tokenRaw)
  return tokens.map((token, i) => ({
    token,
    projectName: numberedDeployName(projectNameRaw, i, tokens.length, defaultBase),
  }))
}

export function buildDenoDeployBatch(
  tokenRaw: string,
  orgDomainRaw: string,
  projectNameRaw: string,
): { entries: DenoDeployEntry[]; error: string | null } {
  const tokens = splitPipeValues(tokenRaw)
  const orgDomains = splitPipeValues(orgDomainRaw)
  if (tokens.length === 0 || orgDomains.length === 0) {
    return { entries: [], error: null }
  }
  if (tokens.length > 1 && orgDomains.length > 1 && tokens.length !== orgDomains.length) {
    return {
      entries: [],
      error: `Jumlah Deno Token (${tokens.length}) dan Organization Domain (${orgDomains.length}) tidak cocok.`,
    }
  }
  const total = Math.max(tokens.length, orgDomains.length)
  const entries: DenoDeployEntry[] = []
  for (let i = 0; i < total; i++) {
    entries.push({
      token: tokens.length === 1 ? tokens[0] : tokens[i],
      orgDomain: orgDomains.length === 1 ? orgDomains[0] : orgDomains[i],
      projectName: numberedDeployName(projectNameRaw, i, total, 'deno-relay'),
    })
  }
  return { entries, error: null }
}

export function formatBulkDeployPreview(names: Array<string | undefined>): string {
  const resolved = names.filter((n): n is string => Boolean(n))
  if (resolved.length <= 1) return ''
  if (resolved.length <= 4) return resolved.join(', ')
  return `${resolved[0]}, ${resolved[1]}, ${resolved[2]}, … ${resolved[resolved.length - 1]}`
}
