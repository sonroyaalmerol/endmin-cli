package demo.kt

class Widget {
    fun render(): Int {
        this.paint()
        return format("a")
    }

    fun paint(): Int {
        return 1
    }

    @Test
    fun checksRender(): Int {
        return render()
    }
}

object Factory {
    fun create(): Widget {
        return Widget()
    }
}

fun format(value: String): Int {
    return value.length
}

fun build(): Widget {
    val widget = Factory.create()
    widget.render()
    return widget
}
