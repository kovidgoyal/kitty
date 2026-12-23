// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

#include "textflag.h"

// func stream_cache_lines(dest, src unsafe.Pointer, num uintptr)
TEXT ·stream_cache_lines(SB), NOSPLIT, $0-24
	MOVQ dest+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ num+16(FP), CX
	TESTQ CX, CX
	JZ done

loop:
	MOVOU 0(SI), X0
	MOVOU 16(SI), X1
	MOVOU 32(SI), X2
	MOVOU 48(SI), X3
	MOVNTO X0, 0(DI)
	MOVNTO X1, 16(DI)
	MOVNTO X2, 32(DI)
	MOVNTO X3, 48(DI)
	ADDQ $64, SI
	ADDQ $64, DI
	DECQ CX
	JNZ loop

done:
	RET

// func finish_history_writes()
TEXT ·finish_history_writes(SB), NOSPLIT, $0-0
	SFENCE
	RET
