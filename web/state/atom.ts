// Storage defines the interface for persistence.
export interface Storage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

export class LocalStorageImpl implements Storage {
  getItem(key: string): string | null {
    return localStorage.getItem(key)
  }

  setItem(key: string, value: string): void {
    localStorage.setItem(key, value)
  }

  removeItem(key: string): void {
    localStorage.removeItem(key)
  }
}

// Atom defines the atom interface.
export interface Atom<T> {
  get(): T
  set: (value: T) => void
  subscribe(callback: () => void): () => void
}

// BasicAtom is the base implementation of an Atom.
export class BasicAtom<T> implements Atom<T> {
  protected _value: T
  protected listeners: Set<() => void>

  constructor(initialValue: T) {
    this._value = initialValue
    this.listeners = new Set()
  }

  get(): T {
    return this._value
  }

  set = (value: T): void => {
    this._value = value
    this.notify()
  }

  subscribe(callback: () => void): () => void {
    this.listeners.add(callback)
    return () => this.listeners.delete(callback)
  }

  protected notify(): void {
    this.listeners.forEach((listener) => listener())
  }
}

export function atom<T>(value: T): Atom<T> {
  return new BasicAtom(value)
}
