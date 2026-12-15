export function format(value: string): string {
  return value.trim();
}

export class Widget {
  static create(): Widget {
    return new Widget();
  }

  render(): string {
    this.paint();
    return format("a");
  }

  paint(): string {
    return "p";
  }
}

export function build(): Widget {
  const widget = Widget.create();
  widget.render();
  return widget;
}
