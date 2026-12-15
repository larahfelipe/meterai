#pragma once

#include <stdbool.h>
#include <stdint.h>

enum {
	mtReadout = 1,
	mtCommand,
	mtChoice,
	mtSubmenu,
};

enum {
	mtPanelHeader = 1,
	mtPanelTitle,
	mtPanelCaption,
	mtPanelMeter,
	mtPanelOutlook,
	mtPanelDivider,
};

enum {
	mtToneNormal = 0,
	mtToneWarning,
	mtToneCritical,
	mtToneMuted,
};

// Every function except the two mtPost ones runs on the main thread only.
bool mtOpen(void);
void mtRun(void);
void mtStop(void);
void mtPostUpdate(void);
void mtPostStop(void);
bool mtSetIcon(const void *png, long length);
void mtSetTooltip(const char *text, long length);
void mtMenuAddSeparator(uintptr_t menu);
uintptr_t mtMenuAddItem(uintptr_t menu, const char *label, long labelLength,
	const char *value, long valueLength, int kind, long tag, bool checked);
void mtMenuAlignColumns(uintptr_t menu);
bool mtPanelShown(void);
void mtPanelBegin(void);
void mtPanelAddLine(int kind, const char *label, long labelLength, const char *value, long valueLength,
	bool hasBar, double fill, double pace, int tone);
void mtPanelEnd(const char *refresh, long refreshLength, const char *options, long optionsLength);
