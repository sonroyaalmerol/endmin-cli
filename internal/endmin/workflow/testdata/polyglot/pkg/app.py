class Greeter:
    def greet(self, name):
        def inner(value):
            return value.strip()
        cleaned = inner(name)
        return format_name(cleaned)


def helper(value):
    return format_name(value)


def test_helper():
    assert helper("a") == "A"
