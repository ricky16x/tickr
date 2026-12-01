// Tiny external store used with useSyncExternalStore for fine-grained live data.
export function createStore(initial) {
  let state = initial;
  const listeners = new Set();
  return {
    get: () => state,
    set(next) {
      state = typeof next === "function" ? next(state) : next;
      listeners.forEach((l) => l());
    },
    subscribe(l) {
      listeners.add(l);
      return () => listeners.delete(l);
    },
  };
}

/** Keyed store: subscribers only wake for the key they care about. */
export function createKeyedStore() {
  const values = new Map();
  const keyListeners = new Map();
  const anyListeners = new Set();
  let version = 0;
  return {
    version: () => version,
    get: (k) => values.get(k),
    all: () => values,
    setMany(entries) {
      const touched = new Set();
      for (const [k, v] of entries) {
        values.set(k, v);
        touched.add(k);
      }
      version++;
      touched.forEach((k) => keyListeners.get(k)?.forEach((l) => l()));
      anyListeners.forEach((l) => l());
    },
    subscribeKey(k, l) {
      if (!keyListeners.has(k)) keyListeners.set(k, new Set());
      keyListeners.get(k).add(l);
      return () => keyListeners.get(k)?.delete(l);
    },
    subscribeAny(l) {
      anyListeners.add(l);
      return () => anyListeners.delete(l);
    },
  };
}
