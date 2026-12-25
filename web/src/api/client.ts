import { fetchResponse } from "@/api/transport"

export class ApiError extends Error {
  status: number
  /** 解析后的错误响应体（如 409 冲突附带的最新配置快照）。 */
  details: Record<string, unknown> | null
  /** 错误响应携带的 ETag（409 会返回最新版本）。 */
  etag: string | null

  constructor(
    status: number,
    message: string,
    details: Record<string, unknown> | null = null,
    etag: string | null = null,
  ) {
    super(message)
    this.name = "ApiError"
    this.status = status
    this.details = details
    this.etag = etag
  }
}

export interface ApiResponseMeta<T> {
  body: T
  etag: string | null
}

function parseEtag(res: Response): string | null {
  const value = res.headers.get("ETag")
  const trimmed = value?.trim()
  return trimmed ? trimmed : null
}

async function parseBody(res: Response): Promise<unknown> {
  const text = await res.text()
  if (!text) return null
  try {
    return JSON.parse(text)
  } catch {
    return text
  }
}

function toApiError(res: Response, body: unknown): ApiError {
  const message =
    body && typeof body === "object" && "error" in body
      ? String((body as { error: string }).error)
      : `请求失败（HTTP ${res.status}）`
  const details =
    body && typeof body === "object" && !Array.isArray(body)
      ? (body as Record<string, unknown>)
      : null
  return new ApiError(res.status, message, details, parseEtag(res))
}

async function requestRaw(path: string, init?: RequestInit): Promise<{ res: Response; body: unknown }> {
  const res = await fetchResponse(path, {
    ...init,
    headers: { ...(init?.body instanceof FormData ? {} : { "Content-Type": "application/json" }), ...init?.headers },
  })
  const body = await parseBody(res)
  return { res, body }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const { res, body } = await requestRaw(path, init)
  if (!res.ok) throw toApiError(res, body)
  return body as T
}

async function requestWithMeta<T>(path: string, init?: RequestInit): Promise<ApiResponseMeta<T>> {
  const { res, body } = await requestRaw(path, init)
  if (!res.ok) throw toApiError(res, body)
  return { body: body as T, etag: parseEtag(res) }
}

export const api = {
  get<T>(path: string): Promise<T> {
    return request<T>(path)
  },
  /** 同时返回响应 ETag，供配置等带乐观并发的接口使用。 */
  getWithMeta<T>(path: string): Promise<ApiResponseMeta<T>> {
    return requestWithMeta<T>(path)
  },
  post<T>(path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
    return request<T>(path, {
      method: "POST",
      headers,
      body: body instanceof FormData ? body : body === undefined ? undefined : JSON.stringify(body),
    })
  },
  put<T>(path: string, body: unknown): Promise<T> {
    return request<T>(path, { method: "PUT", body: JSON.stringify(body) })
  },
  /** 带额外请求头（如 If-Match）的 PUT，并返回响应 ETag。 */
  putWithMeta<T>(
    path: string,
    body: unknown,
    headers?: Record<string, string>,
    /** 页面关闭后请求照样发完 */
    keepalive?: boolean,
  ): Promise<ApiResponseMeta<T>> {
    return requestWithMeta<T>(path, {
      method: "PUT",
      body: JSON.stringify(body),
      headers,
      ...(keepalive ? { keepalive } : {}),
    })
  },
  patch<T>(path: string, body: unknown): Promise<T> {
    return request<T>(path, { method: "PATCH", body: JSON.stringify(body) })
  },
  delete<T>(path: string): Promise<T> {
    return request<T>(path, { method: "DELETE" })
  },
}
