type TurnstileOptions = {
  sitekey: string
  action: string
  appearance: 'always'
  theme: 'auto'
  size: 'normal' | 'compact'
  language: string
  retry: 'never'
  'refresh-expired': 'auto'
  'response-field': false
  callback: (token: string) => void
  'expired-callback': () => void
  'error-callback': () => void
  'timeout-callback': () => void
}

type Turnstile = {
  render(container: HTMLElement, options: TurnstileOptions): string
  reset(widget: string): void
  remove(widget: string): void
}

declare global {
  interface Window {
    turnstile?: Turnstile
  }
}

let loading: Promise<Turnstile> | undefined

export function loadTurnstile(): Promise<Turnstile> {
  if (window.turnstile) return Promise.resolve(window.turnstile)
  loading ??= new Promise<Turnstile>((resolve, reject) => {
    const script = document.createElement('script')
    script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
    script.async = true
    const deadline = window.setTimeout(failed, 15000)

    function failed() {
      window.clearTimeout(deadline)
      script.remove()
      reject(new Error('Turnstile script unavailable'))
    }

    script.onload = () => {
      if (!window.turnstile) return failed()
      window.clearTimeout(deadline)
      resolve(window.turnstile)
    }
    script.onerror = failed
    document.head.append(script)
  }).catch(error => {
    loading = undefined
    throw error
  })
  return loading
}
