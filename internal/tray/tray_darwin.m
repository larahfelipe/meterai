//go:build darwin && cgo

#import <Cocoa/Cocoa.h>

#include "_cgo_export.h"

// The icon is painted at 32 px, so 16 pt maps one pixel to one Retina pixel.
static const CGFloat iconPoints = 16;
static const CGFloat columnGap = 24;

@interface MTMenuController : NSObject <NSMenuDelegate>
@end

@implementation MTMenuController
- (void)menuNeedsUpdate:(NSMenu *)menu {
	[menu removeAllItems];
	goMenuNeedsUpdate((uintptr_t)(__bridge void *)menu);
}

- (void)choose:(NSMenuItem *)item {
	goMenuChosen(item.tag);
}
@end

static NSStatusItem *statusItem;
static MTMenuController *controller;

static NSString *text(const char *bytes, long length) {
	if (length <= 0) {
		return @"";
	}
	NSString *decoded = [[NSString alloc] initWithBytes:bytes length:(NSUInteger)length encoding:NSUTF8StringEncoding];
	return decoded ?: @"";
}

static NSMenu *menuFrom(uintptr_t handle) {
	return (__bridge NSMenu *)(void *)handle;
}

// These also run outside [NSApp run], where no autorelease pool is ever
// drained, so each brings its own.
bool mtOpen(void) {
	if (!NSThread.isMainThread) {
		return false;
	}
	@autoreleasepool {
		[NSApplication sharedApplication];
		// An accessory has no Dock icon and no menu bar of its own.
		[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
		controller = [MTMenuController new];
		NSMenu *menu = [NSMenu new];
		menu.autoenablesItems = NO;
		menu.delegate = controller;
		statusItem = [NSStatusBar.systemStatusBar statusItemWithLength:NSSquareStatusItemLength];
		statusItem.menu = menu;
	}
	return true;
}

void mtRun(void) {
	[NSApp run];
	@autoreleasepool {
		[NSStatusBar.systemStatusBar removeStatusItem:statusItem];
		statusItem = nil;
		controller = nil;
	}
}

// stop: takes effect only after the run loop handles one more event.
void mtStop(void) {
	[statusItem.menu cancelTrackingWithoutAnimation];
	[NSApp stop:nil];
	NSEvent *wake = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
	                                   location:NSZeroPoint
	                              modifierFlags:0
	                                  timestamp:0
	                               windowNumber:0
	                                    context:nil
	                                    subtype:0
	                                      data1:0
	                                      data2:0];
	[NSApp postEvent:wake atStart:YES];
}

void mtPostUpdate(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		goUpdate();
	});
}

void mtPostStop(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		mtStop();
	});
}

bool mtSetIcon(const void *png, long length) {
	@autoreleasepool {
		NSImage *image = [[NSImage alloc] initWithData:[NSData dataWithBytes:png length:(NSUInteger)length]];
		if (image == nil) {
			return false;
		}
		image.size = NSMakeSize(iconPoints, iconPoints);
		statusItem.button.image = image;
		return true;
	}
}

void mtSetTooltip(const char *bytes, long length) {
	@autoreleasepool {
		NSString *tip = text(bytes, length);
		statusItem.button.toolTip = tip;
		statusItem.button.accessibilityLabel = tip;
	}
}

void mtMenuAddSeparator(uintptr_t menu) {
	[menuFrom(menu) addItem:NSMenuItem.separatorItem];
}

// The value column waits in representedObject until mtMenuAlignColumns has
// measured every row of the menu.
uintptr_t mtMenuAddItem(uintptr_t menu, const char *label, long labelLength,
	const char *value, long valueLength, int kind, long tag, bool checked) {
	NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:text(label, labelLength) action:NULL keyEquivalent:@""];
	if (valueLength > 0) {
		item.representedObject = text(value, valueLength);
	}
	uintptr_t opened = 0;
	switch (kind) {
	case mtReadout:
		item.enabled = NO;
		break;
	case mtCommand:
	case mtChoice:
		item.target = controller;
		item.action = @selector(choose:);
		item.tag = tag;
		if (kind == mtChoice) {
			item.state = checked ? NSControlStateValueOn : NSControlStateValueOff;
		}
		break;
	case mtSubmenu: {
		NSMenu *submenu = [[NSMenu alloc] initWithTitle:item.title];
		submenu.autoenablesItems = NO;
		item.submenu = submenu;
		opened = (uintptr_t)(__bridge void *)submenu;
		break;
	}
	}
	[menuFrom(menu) addItem:item];
	return opened;
}

// A right-aligned tab stop past the widest row puts every value flush right.
void mtMenuAlignColumns(uintptr_t handle) {
	NSMenu *menu = menuFrom(handle);
	NSFont *font = menu.font ?: [NSFont menuFontOfSize:0];
	NSDictionary *measured = @{NSFontAttributeName : font};
	CGFloat labels = 0, values = 0, plain = 0;
	for (NSMenuItem *item in menu.itemArray) {
		CGFloat width = [item.title sizeWithAttributes:measured].width;
		NSString *value = item.representedObject;
		if (value == nil) {
			plain = MAX(plain, width);
			continue;
		}
		labels = MAX(labels, width);
		values = MAX(values, [value sizeWithAttributes:measured].width);
	}
	if (values == 0) {
		return;
	}
	NSMutableParagraphStyle *style = [NSMutableParagraphStyle new];
	CGFloat edge = ceil(MAX(labels + columnGap + values, plain));
	style.tabStops = @[ [[NSTextTab alloc] initWithTextAlignment:NSTextAlignmentRight location:edge options:@{}] ];
	for (NSMenuItem *item in menu.itemArray) {
		NSString *value = item.representedObject;
		if (value == nil) {
			continue;
		}
		NSMutableDictionary *attributes = [@{NSFontAttributeName : font, NSParagraphStyleAttributeName : style} mutableCopy];
		// An attributed title is not dimmed for a disabled item on its own.
		if (!item.enabled) {
			attributes[NSForegroundColorAttributeName] = NSColor.disabledControlTextColor;
		}
		NSString *row = [NSString stringWithFormat:@"%@\t%@", item.title, value];
		item.attributedTitle = [[NSAttributedString alloc] initWithString:row attributes:attributes];
	}
}
