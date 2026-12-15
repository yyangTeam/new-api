import {
  ComboboxInput,
  type ComboboxInputOption,
} from '@/components/ui/combobox-input'
import { render, screen, userEvent, waitFor, within } from '@/test/test-utils'

const options: ComboboxInputOption[] = [
  { value: 'apple', label: 'Apple' },
  { value: 'banana', label: 'Banana' },
  { value: 'cherry', label: 'Cherry' },
]

describe('ComboboxInput', () => {
  test('renders input with combobox role', () => {
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
      />
    )
    expect(screen.getByRole('combobox')).toBeInTheDocument()
  })

  test('renders with placeholder', () => {
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
        placeholder='Search...'
      />
    )
    expect(screen.getByPlaceholderText('Search...')).toBeInTheDocument()
  })

  test('displays selected option label', () => {
    render(
      <ComboboxInput
        options={options}
        value='apple'
        onValueChange={vi.fn()}
      />
    )
    expect(screen.getByDisplayValue('Apple')).toBeInTheDocument()
  })

  test('opens dropdown on focus', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
      />
    )
    await user.click(screen.getByRole('combobox'))
    expect(screen.getByRole('listbox')).toBeInTheDocument()
  })

  test('keeps the list next to its drawer input when the visual viewport shrinks and restores', async () => {
    const user = userEvent.setup()
    const viewport = Object.assign(new EventTarget(), {
      width: 400,
      height: 840,
      offsetLeft: 0,
      offsetTop: 0,
    })
    vi.stubGlobal('visualViewport', viewport)
    onTestFinished(() => {
      vi.unstubAllGlobals()
    })

    render(
      <div
        role='dialog'
        aria-label='Filters'
        style={{
          position: 'fixed',
          overflow: 'hidden',
          willChange: 'transform',
        }}
      >
        <ComboboxInput options={options} onValueChange={vi.fn()} />
      </div>
    )
    const drawer = screen.getByRole('dialog', { name: 'Filters' })
    const input = within(drawer).getByRole('combobox')
    let drawerTop = 300
    let inputTop = 600
    // jsdom has no layout; simulate the rectangles the browser exposes.
    drawer.getBoundingClientRect = () =>
      new DOMRect(0, drawerTop, 400, 840 - drawerTop)
    input.getBoundingClientRect = () => new DOMRect(20, inputTop, 200, 32)
    Object.defineProperties(drawer, {
      clientWidth: { value: 400 },
      clientHeight: { get: () => 840 - drawerTop },
    })

    await user.click(input)
    const list = await within(drawer).findByRole('listbox')
    const popup = list.parentElement
    if (!popup) throw new Error('Expected the list inside its popup')
    // The drawer begins 300px down the viewport, so its local top is 336px.
    expect(popup).toHaveStyle({ top: '336px', left: '20px', width: '200px' })

    // Simulate the drawer moving with the keyboard, without window.resize.
    drawerTop = 310
    inputTop = 350
    viewport.height = 445
    viewport.dispatchEvent(new Event('resize'))
    await waitFor(() => {
      expect(popup).toHaveStyle({ top: '76px', maxHeight: '59px' })
    })

    drawerTop = 300
    inputTop = 600
    viewport.height = 840
    viewport.dispatchEvent(new Event('resize'))
    await waitFor(() => {
      expect(popup).toHaveStyle({ top: '336px', maxHeight: '204px' })
    })
  })

  test('filters options based on input', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
      />
    )
    const input = screen.getByRole('combobox')
    await user.click(input)
    await user.type(input, 'ban')
    const listItems = screen.getAllByRole('option')
    expect(listItems).toHaveLength(1)
    expect(screen.getByText('Banana')).toBeInTheDocument()
  })

  test('calls onValueChange when option is selected', async () => {
    const onValueChange = vi.fn()
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={onValueChange}
      />
    )
    await user.click(screen.getByRole('combobox'))
    await user.click(screen.getByText('Cherry'))
    expect(onValueChange).toHaveBeenCalledWith('cherry')
  })

  test('closes dropdown on escape', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
      />
    )
    const input = screen.getByRole('combobox')
    await user.click(input)
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })

  test('keyboard navigation with arrow keys', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
      />
    )
    const input = screen.getByRole('combobox')
    await user.click(input)
    await user.keyboard('{ArrowDown}')
    const highlighted = screen.getByText('Apple').closest('[data-highlighted]')
    expect(highlighted).toBeInTheDocument()
  })

  test('renders with custom id', () => {
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
        id='my-combobox'
      />
    )
    expect(screen.getByRole('combobox')).toHaveAttribute('id', 'my-combobox')
  })

  test('does not open on focus when openOnFocus is false', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value=''
        onValueChange={vi.fn()}
        openOnFocus={false}
      />
    )
    await user.tab()
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })

  test('shows check icon for selected option', async () => {
    const user = userEvent.setup()
    render(
      <ComboboxInput
        options={options}
        value='apple'
        onValueChange={vi.fn()}
      />
    )
    await user.click(screen.getByRole('combobox'))
    const selectedOption = screen.getByText('Apple').closest('[aria-selected="true"]')
    expect(selectedOption).toBeInTheDocument()
  })

  test('displays raw value when no matching option', () => {
    render(
      <ComboboxInput
        options={options}
        value='custom-value'
        onValueChange={vi.fn()}
      />
    )
    expect(screen.getByDisplayValue('custom-value')).toBeInTheDocument()
  })
})
