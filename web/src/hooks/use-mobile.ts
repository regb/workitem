import { useEffect, useState } from 'react'

// The width below which the app lays out for a phone (Tailwind's md).
const mobileQuery = '(max-width: 767px)'

// useIsMobile reports whether the window is phone-sized, following resizes.
export function useIsMobile() {
  const [mobile, setMobile] = useState(() => typeof window !== 'undefined' && !!window.matchMedia?.(mobileQuery).matches)
  useEffect(() => {
    const query = window.matchMedia?.(mobileQuery)
    if (!query) return
    const update = () => setMobile(query.matches)
    update()
    query.addEventListener('change', update)
    return () => query.removeEventListener('change', update)
  }, [])
  return mobile
}
