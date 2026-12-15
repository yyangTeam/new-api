import { Turnstile } from '@/components/turnstile'
import { render } from '@/test/test-utils'

describe('Turnstile', () => {
  test('renders a div container', () => {
    const onVerify = vi.fn()
    const { container } = render(
      <Turnstile siteKey='test-key' onVerify={onVerify} />
    )
    expect(container.querySelector('div')).toBeInTheDocument()
  })

  test('applies custom className', () => {
    const onVerify = vi.fn()
    const { container } = render(
      <Turnstile
        siteKey='test-key'
        onVerify={onVerify}
        className='custom-turnstile'
      />
    )
    const div = container.firstElementChild
    expect(div).toHaveClass('custom-turnstile')
  })

  test('calls window.turnstile.render when available', () => {
    const mockRender = vi.fn()
    window.turnstile = { render: mockRender, remove: vi.fn() }

    const onVerify = vi.fn()
    render(<Turnstile siteKey='my-key' onVerify={onVerify} />)

    expect(mockRender).toHaveBeenCalledTimes(1)
    expect(mockRender.mock.calls[0][1]).toMatchObject({
      sitekey: 'my-key',
    })

    delete window.turnstile
  })

  test('mounts the current challenge after navigation during script load', () => {
    document.querySelector('#cf-turnstile')?.remove()
    const firstVerify = vi.fn()
    const secondVerify = vi.fn()
    const first = render(<Turnstile siteKey='sign-in' onVerify={firstVerify} />)
    const script = document.querySelector('#cf-turnstile')
    if (!script) throw new Error('Turnstile did not load a script')

    try {
      first.unmount()
      const second = render(
        <Turnstile siteKey='deleted-account' onVerify={secondVerify} />
      )
      const renderWidget = vi.fn<NonNullable<Window['turnstile']>['render']>(
        () => 'active-widget'
      )
      const removeWidget = vi.fn()
      window.turnstile = { render: renderWidget, remove: removeWidget }
      script.dispatchEvent(new Event('load'))

      expect(renderWidget).toHaveBeenCalledExactlyOnceWith(
        second.container.firstElementChild,
        expect.objectContaining({ sitekey: 'deleted-account' })
      )
      const callback = renderWidget.mock.calls[0][1].callback as (
        token: string
      ) => void
      callback('fixture-response')
      expect(secondVerify).toHaveBeenCalledWith('fixture-response')
      expect(firstVerify).not.toHaveBeenCalled()

      second.unmount()
      callback('late-response')
      expect(removeWidget).toHaveBeenCalledWith('active-widget')
      expect(secondVerify).toHaveBeenCalledTimes(1)
    } finally {
      delete window.turnstile
      script.remove()
    }
  })

  test('creates script tag when turnstile not available', () => {
    delete window.turnstile
    const onVerify = vi.fn()
    render(<Turnstile siteKey='key' onVerify={onVerify} />)

    const script = document.querySelector('#cf-turnstile')
    expect(script).toBeInTheDocument()

    // Cleanup
    script?.remove()
  })
})
