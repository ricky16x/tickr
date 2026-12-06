export interface Store<T> {
  get: () => T;
  set: (next: T | ((prev: T) => T)) => void;
  subscribe: (listener: () => void) => () => void;
}

export interface KeyedStore<V> {
  version: () => number;
  get: (key: string) => V | undefined;
  all: () => Map<string, V>;
  setMany: (entries: Iterable<[string, V]>) => void;
  subscribeKey: (key: string, listener: () => void) => () => void;
  subscribeAny: (listener: () => void) => () => void;
}

// Tiny external store used with useSyncExternalStore for fine-grained live data.
export function createStore<T>(initial: T): Store<T> {
  let state = initial;
  const listeners = new Set<() => void>();
  return {
    get: () => state,
    set(next) {
      state = typeof next === "function" ? (next as (prev: T) => T)(state) : next;
      listeners.forEach((l) => l());
    },
    subscribe(l) {
      listeners.add(l);
      return () => {
        listeners.delete(l);
      };
    },
  };
}

/** Keyed store: subscribers only wake for the key they care about. */
export function createKeyedStore<V>(): KeyedStore<V> {
  const values = new Map<string, V>();
  const keyListeners = new Map<string, Set<() => void>>();
  const anyListeners = new Set<() => void>();
  let version = 0;
  return {
    version: () => version,
    get: (k) => values.get(k),
    all: () => values,
    setMany(entries) {
      const touched = new Set<string>();
      for (const [k, v] of entries) {
        values.set(k, v);
        touched.add(k);
      }
      version++;
      touched.forEach((k) => keyListeners.get(k)?.forEach((l) => l()));
      anyListeners.forEach((l) => l());
    },
    subscribeKey(k, l) {
      let set = keyListeners.get(k);
      if (!set) {
        set = new Set<() => void>();
        keyListeners.set(k, set);
      }
      set.add(l);
      return () => {
        keyListeners.get(k)?.delete(l);
      };
    },
    subscribeAny(l) {
      anyListeners.add(l);
      return () => {
        anyListeners.delete(l);
      };
    },
  };
}
