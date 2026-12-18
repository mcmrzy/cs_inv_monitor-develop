/**
 * 外部服务地址（CDN 多子域模式）
 *
 * 通过构建参数注入（VITE_API_BASE / VITE_WS_BASE，见 Dockerfile 的 ARG）：
 *   VITE_API_BASE=https://api.example.com/api/v1
 *   VITE_WS_BASE=wss://api.example.com/ws
 *
 * VITE_DIRECT_IP_HOST 指定直连源站入口，访问该 IP 时使用同源网关。
 * 未注入服务地址时也使用同源相对路径。
 */

const directIpHost = import.meta.env.VITE_DIRECT_IP_HOST
const useSameOrigin = Boolean(directIpHost && globalThis.location?.hostname === directIpHost)

export const API_BASE: string = (!useSameOrigin && import.meta.env.VITE_API_BASE) || '/api/v1'

export const WS_BASE: string = (!useSameOrigin && import.meta.env.VITE_WS_BASE) || '/ws'

/** API 域名源（如 https://api.example.com），未注入时返回空字符串 */
function apiOrigin(): string {
  if (!API_BASE.startsWith('http')) return ''
  return API_BASE.match(/^(https?:\/\/[^/]+)/)?.[1] ?? ''
}

/**
 * 将服务端返回的相对资源路径（如 /uploads/avatars/xxx）解析为可访问的绝对地址。
 * - 已是完整 URL（http/https）时原样返回
 * - 注入 API 域名后，/uploads/ 资源指向 API 域（图片跨域加载不受 CORS 限制）
 * - 未注入时保持相对路径（由部署方 nginx 转发）
 */
export function resolveMediaUrl(path?: string | null, isAvatar = false): string | undefined {
  // Avatar 使用默认图
  if (!path) {
    if (isAvatar) return '/images/avatar_default.webp'
    return undefined
  }
  if (/^https?:\/\//.test(path)) return path
  if (path.startsWith('/uploads/')) {
    const origin = apiOrigin()
    if (origin) return `${origin}${path}`
  }
  return path
}
