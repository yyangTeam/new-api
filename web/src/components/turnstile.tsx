/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useEffect, useEffectEvent, useRef } from 'react'

declare global {
  interface Window {
    turnstile?: {
      render: (element: HTMLElement, options: Record<string, unknown>) => string
      remove?: (widgetId: string) => void
    }
  }
}

interface TurnstileProps {
  siteKey: string
  onVerify: (token: string) => void
  onExpire?: () => void
  className?: string
}

export function Turnstile({
  siteKey,
  onVerify,
  onExpire,
  className,
}: TurnstileProps) {
  const ref = useRef<HTMLDivElement | null>(null)
  const verify = useEffectEvent(onVerify)
  const expire = useEffectEvent(() => onExpire?.())

  useEffect(() => {
    const element = ref.current
    if (!element) return

    let active = true
    let widgetId: string | undefined
    const render = () => {
      if (!active || !window.turnstile) return
      const clearToken = () => {
        if (active) expire()
      }
      try {
        widgetId = window.turnstile.render(element, {
          sitekey: siteKey,
          callback: (token: string) => {
            if (active) verify(token)
          },
          'error-callback': clearToken,
          'expired-callback': clearToken,
        })
      } catch {
        clearToken()
      }
    }

    let script: HTMLScriptElement | null = null
    if (window.turnstile) {
      render()
    } else {
      script = document.querySelector<HTMLScriptElement>('#cf-turnstile')
      if (!script) {
        const created = document.createElement('script')
        created.id = 'cf-turnstile'
        created.src =
          'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
        created.async = true
        created.defer = true
        created.addEventListener('error', () => created.remove(), {
          once: true,
        })
        document.head.appendChild(created)
        script = created
      }
      // A previous route may already be loading the shared script.
      script.addEventListener('load', render, { once: true })
    }

    return () => {
      active = false
      script?.removeEventListener('load', render)
      if (widgetId) window.turnstile?.remove?.(widgetId)
    }
  }, [siteKey])

  return <div ref={ref} className={className} />
}
