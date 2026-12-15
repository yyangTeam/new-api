import { getAboutContent } from '@/features/about/api'

vi.mock('@/lib/api', () => ({
  api: {
    get: vi.fn(),
  },
}))

import { api } from '@/lib/api'

describe('getAboutContent', () => {
  test('calls api.get with correct endpoint and returns data', async () => {
    const mockResponse = {
      data: { success: true, message: 'ok', data: '# About Us' },
    }
    vi.mocked(api.get).mockResolvedValue(mockResponse)

    const result = await getAboutContent()

    // The endpoint opts out of the global `Cache-Control: no-store` so the
    // browser can revalidate with an ETag and get 304 responses.
    expect(api.get).toHaveBeenCalledWith('/api/about', {
      headers: { 'Cache-Control': null },
    })
    expect(result).toEqual(mockResponse.data)
  })

  test('returns response with empty data field', async () => {
    const mockResponse = {
      data: { success: true, message: 'ok', data: '' },
    }
    vi.mocked(api.get).mockResolvedValue(mockResponse)

    const result = await getAboutContent()
    expect(result.data).toBe('')
  })

  test('propagates errors from api.get', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('Network error'))

    await expect(getAboutContent()).rejects.toThrow('Network error')
  })
})
