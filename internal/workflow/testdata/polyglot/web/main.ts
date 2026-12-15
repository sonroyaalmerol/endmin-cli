export class Store {
  items: string[] = [];

  load(): string[] {
    this.items = fetchItems();
    return this.items;
  }
}

export function run(): string[] {
  const store = new Store();
  const items = store.load();
  return items;
}
