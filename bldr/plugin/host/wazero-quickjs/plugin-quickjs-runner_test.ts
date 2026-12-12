import { ESModulesEvaluator, ModuleRunner } from 'vite/module-runner'
import type { BackendAPI } from '../../../sdk/plugin.js'
import * as mock from 'starpc/mock'

/**
 * main verifies that Vite's ModuleRunner and ESModulesEvaluator evaluate a
 * module inside QuickJS without requiring native dynamic import().
 */
export default async function main(backendAPI: BackendAPI) {
  // QuickJS does not ship a WHATWG URL global; provide a minimal shim for
  // vite/module-runner's pathToFileURL helper.
  const g = globalThis as { URL?: unknown }
  if (typeof g.URL === 'undefined') {
    g.URL = class MinimalURL {
      href: string
      constructor(input: string, base?: string) {
        this.href = base
          ? `${base.replace(/\/+$/, '')}/${input.replace(/^\/+/, '')}`
          : input
      }
      toString() {
        return this.href
      }
    }
  }

  // Construct a ModuleRunner with an in-memory transport serving one module.
  const runner = new ModuleRunner(
    {
      sourcemapInterceptor: false,
      transport: {
        async invoke(payload: unknown) {
          const custom = payload as {
            data?: { name?: string; data?: unknown[] }
          }
          const name = custom?.data?.name
          const args = custom?.data?.data ?? []
          if (name === 'getBuiltins') {
            return { result: [] }
          }
          if (name === 'fetchModule') {
            const id = String(args[0] ?? '')
            return {
              result: {
                code: '__vite_ssr_exports__.answer = 42;',
                id,
                file: id,
                url: id,
                invalidate: false,
              },
            }
          }
          return { result: null }
        },
      },
      hmr: false,
    },
    new ESModulesEvaluator(),
  )

  // Evaluate the module and send its exported value over MockRequest.
  const mod = (await runner.import('/backend-probe.ts')) as { answer: number }
  if (mod.answer !== 42) {
    throw new Error(`unexpected module runner answer: ${String(mod.answer)}`)
  }
  const mockClient = new mock.MockClient(backendAPI.client)
  await mockClient.MockRequest({ body: `runner:${mod.answer}` })
}
