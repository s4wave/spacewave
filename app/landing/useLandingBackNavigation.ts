import { useCallback } from 'react'
import { useHistory } from '@s4wave/web/router/history-router-context.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'

// useLandingBackNavigation prefers tab-local history and falls back to the
// landing page.
export function useLandingBackNavigation() {
  const history = useHistory()
  const navigate = useNavigate()

  return useCallback(() => {
    if (history?.canGoBack) {
      history.goBack()
      return
    }
    navigate({ path: '/' })
  }, [history, navigate])
}
