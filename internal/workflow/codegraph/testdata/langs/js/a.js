export function format(value) {
  return String(value);
}

export class Widget {
  static create() {
    return new Widget();
  }

  render() {
    this.paint();
    return format("a");
  }

  paint() {
    return 1;
  }
}

export function build() {
  const widget = Widget.create();
  widget.render();
  return widget;
}
