class Greeter:
    def greet(self, name):
        cleaned = name.strip()
        return format_name(cleaned)


def helper(value):
    return format_name(value)


def test_helper():
    assert helper("a") == "A"
