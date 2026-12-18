#include "textflag.h"

TEXT lookup<>(SB),NOSPLIT,$0-0
 JMP endmin_dlsym(SB)
GLOBL ·lookupSymbol(SB),RODATA,$8
DATA ·lookupSymbol(SB)/8,$lookup<>(SB)
