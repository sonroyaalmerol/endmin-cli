module Demo
  class Widget
    def render
      paint
    end

    def paint
      1
    end
  end

  module Util
    def self.format_name(value)
      value.strip
    end
  end
end

def build
  Demo::Util.format_name("a")
end
