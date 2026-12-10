class A:
    def m(self):
        return 1

    def run(self):
        return self.m()


class B:
    def m(self):
        return 2


def m():
    return 3


def call_m():
    return m()
