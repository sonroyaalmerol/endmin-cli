export function format(value: string): string {
  return value.trim();
}

export class Panel {
  static create(): Panel {
    return new Panel();
  }

  render(): string {
    this.paint();
    return format("a");
  }

  paint(): string {
    return "p";
  }
}

export function build(): Panel {
  const panel = Panel.create();
  panel.render();
  return panel;
}
