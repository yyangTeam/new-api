import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, act } from '@testing-library/react'

import { useTurnstile } from '@/features/auth/hooks/use-turnstile'

const mockUseStatus = vi.fn()

vi.mock('@/hooks/use-status', () => ({
  useStatus: () => mockUseStatus(),
}))

vi.mock('sonner', () => ({
  toast: {
    info: vi.fn(),
    error: vi.fn(),
    success: vi.fn(),
  },
}))

describe('useTurnstile', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('reports turnstile disabled when status has no turnstile config', () => {
    mockUseStatus.mockReturnValue({ status: {} })
    const { result } = renderHook(() => useTurnstile())

    expect(result.current.isTurnstileEnabled).toBe(false)
    expect(result.current.turnstileProps.siteKey).toBe('')
  })

  it('reports turnstile enabled when status has both turnstile_check and turnstile_site_key', () => {
    mockUseStatus.mockReturnValue({
      status: { turnstile_check: true, turnstile_site_key: 'site-key-123' },
    })
    const { result } = renderHook(() => useTurnstile())

    expect(result.current.isTurnstileEnabled).toBe(true)
    expect(result.current.turnstileProps.siteKey).toBe('site-key-123')
    // No token verified yet, so the widget is not ready.
    expect(result.current.turnstileReady).toBe(false)
  })

  it('consumes an empty token when turnstile is disabled', () => {
    mockUseStatus.mockReturnValue({ status: {} })
    const { result } = renderHook(() => useTurnstile())

    expect(result.current.consumeTurnstileToken()).toBe('')
  })

  it('refuses to consume when turnstile is enabled but token is empty', async () => {
    const { toast } = await import('sonner')
    mockUseStatus.mockReturnValue({
      status: { turnstile_check: true, turnstile_site_key: 'key' },
    })
    const { result } = renderHook(() => useTurnstile())

    expect(result.current.consumeTurnstileToken()).toBe(null)
    expect(toast.info).toHaveBeenCalled()
  })

  it('consumes the verified token and rotates the widget', () => {
    mockUseStatus.mockReturnValue({
      status: { turnstile_check: true, turnstile_site_key: 'key' },
    })
    const { result } = renderHook(() => useTurnstile())

    act(() => {
      result.current.turnstileProps.onVerify('valid-token')
    })

    let token: string | null = null
    act(() => {
      token = result.current.consumeTurnstileToken()
    })
    expect(token).toBe('valid-token')
    expect(result.current.turnstileWidgetKey).toBe(1)

    // The token is cleared after consumption, so a second consume is refused.
    expect(result.current.consumeTurnstileToken()).toBe(null)
  })

  it('clears the token when the widget expires', () => {
    mockUseStatus.mockReturnValue({
      status: { turnstile_check: true, turnstile_site_key: 'key' },
    })
    const { result } = renderHook(() => useTurnstile())

    act(() => {
      result.current.turnstileProps.onVerify('new-token')
    })
    expect(result.current.turnstileReady).toBe(true)

    act(() => {
      result.current.turnstileProps.onExpire()
    })
    expect(result.current.turnstileReady).toBe(false)
  })
})
