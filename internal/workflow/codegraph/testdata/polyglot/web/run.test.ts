export function loadsStore(): number {
  const store = new Store();
  return store.load().length;
}
