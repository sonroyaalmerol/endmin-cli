import util


class Greeter:
    def greet(self, name):
        return name.strip()


class Helper:
    @staticmethod
    def build():
        return Greeter()


def helper(value):
    return util.format_name(value)


def run_all():
    greeting = Helper.build()
    other = format_name("a")
    return greeting, other, helper("b")


def testx():
    return helper("c")
