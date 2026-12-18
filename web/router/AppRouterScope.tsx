import type { ReactNode } from 'react'

import { AppRouterContext } from './app-router-context.js'
import { useNavigate } from './router-context.js'

// AppRouterScope marks the enclosing router as the app router for its
// subtree. Render it directly inside the router that navigates app routes.
export function AppRouterScope({ children }: { children: ReactNode }) {
  const navigate = useNavigate()
  return (
    <AppRouterContext.Provider value={navigate}>
      {children}
    </AppRouterContext.Provider>
  )
}
