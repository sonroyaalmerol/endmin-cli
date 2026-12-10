#include <stdio.h>

struct point {
    int x;
};

static int helper(int value) {
    return value + 1;
}

int compute(int value) {
    return helper(value);
}
