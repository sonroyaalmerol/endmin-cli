<?php

namespace Demo;

class Widget
{
    public static function create()
    {
        return new Widget();
    }

    public function render()
    {
        $this->paint();
        return helper();
    }

    public function paint()
    {
        return 1;
    }
}

function helper()
{
    return 2;
}

function build()
{
    $widget = Widget::create();
    return $widget->render();
}
