// no-polling-timer forbids raw setInterval calls and setTimeout-in-loop polling
// patterns in Spacewave TypeScript sources. Subscribe to a watched resource or
// stream instead, or use useClock(periodMs) for time-only UI clocks.

const LOOP_TYPES = new Set([
  'ForStatement',
  'WhileStatement',
  'DoWhileStatement',
  'ForInStatement',
  'ForOfStatement',
])

function calleeTimerName(callee) {
  if (!callee) return null
  if (callee.type === 'Identifier') {
    if (callee.name === 'setInterval' || callee.name === 'setTimeout') {
      return callee.name
    }
    return null
  }
  if (
    callee.type === 'MemberExpression' &&
    !callee.computed &&
    callee.object.type === 'Identifier' &&
    (callee.object.name === 'window' || callee.object.name === 'globalThis') &&
    callee.property.type === 'Identifier' &&
    (callee.property.name === 'setInterval' ||
      callee.property.name === 'setTimeout')
  ) {
    return callee.property.name
  }
  return null
}

function insideLoop(node) {
  for (let cur = node.parent; cur; cur = cur.parent) {
    if (LOOP_TYPES.has(cur.type)) return true
  }
  return false
}

export default {
  meta: { name: 'no-polling-timer' },
  rules: {
    'no-set-interval': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Forbid raw setInterval calls outside the canonical useClock hook',
        },
        messages: {
          avoid:
            'Avoid raw setInterval polling; subscribe to a watched source or use useClock(periodMs) from @s4wave/web/hooks/useClock.js for time-only updates.',
        },
      },
      create(context) {
        return {
          CallExpression(node) {
            if (calleeTimerName(node.callee) === 'setInterval') {
              context.report({ node, messageId: 'avoid' })
            }
          },
        }
      },
    },
    'no-timeout-loop': {
      meta: {
        type: 'problem',
        docs: {
          description: 'Forbid setTimeout inside loops (sleep/retry polling)',
        },
        messages: {
          avoid:
            'Avoid setTimeout inside a loop to poll for state changes; subscribe to a watch or readiness event instead.',
        },
      },
      create(context) {
        return {
          CallExpression(node) {
            if (
              calleeTimerName(node.callee) === 'setTimeout' &&
              insideLoop(node)
            ) {
              context.report({ node, messageId: 'avoid' })
            }
          },
        }
      },
    },
  },
}
