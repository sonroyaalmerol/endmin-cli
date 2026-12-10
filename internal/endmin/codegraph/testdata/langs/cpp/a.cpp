class Widget {
public:
    static Widget create() {
        return Widget();
    }

    int render() {
        return this->paint();
    }

    int paint() {
        return helper();
    }
};

int helper() {
    return 1;
}

int build() {
    Widget widget = Widget::create();
    return widget.render();
}
