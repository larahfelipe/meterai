//go:build darwin && cgo

#import <Cocoa/Cocoa.h>

#include "_cgo_export.h"

// The icon is painted at 32 px, so 16 pt maps one pixel to one Retina pixel.
static const CGFloat iconPoints = 16;
static const CGFloat columnGap = 24;

static const CGFloat panelWidth = 300;
static const CGFloat panelInset = 14;
static const CGFloat rowSpacing = 6;
static const CGFloat groupSpacing = 10;
static const CGFloat barGap = 3;
static const CGFloat barHeight = 6;
static const CGFloat paceWidth = 2;
static const CGFloat trackAlpha = 0.12;
// The panel states ages in whole minutes; half a minute keeps them current.
static const NSTimeInterval panelRefreshSeconds = 30;

@interface MTController : NSObject <NSMenuDelegate, NSPopoverDelegate>
@end

static NSStatusItem *statusItem;
static MTController *controller;
static NSMenu *statusMenu;
static NSMenu *optionsMenu;
static NSPopover *popover;
static NSView *panelContainer;
static NSTimer *panelTimer;
static NSEvent *panelClosedBy;
// Replaced views may hold the button whose own action replaced them. They are
// let go once the run loop is back in its default mode, which no button's or
// menu's tracking runs in, so none is freed inside its action.
static NSMutableArray<NSView *> *panelRetired;

// The panel under construction, between mtPanelBegin and mtPanelEnd.
static NSStackView *panelBuilding;
static NSView *panelLastRow;
static CGFloat panelSpacingAfterLast;

@implementation MTController
- (void)menuNeedsUpdate:(NSMenu *)menu {
	[menu removeAllItems];
	goMenuNeedsUpdate((uintptr_t)(__bridge void *)menu, menu == optionsMenu);
}

- (void)choose:(NSMenuItem *)item {
	goMenuChosen(item.tag);
}

// A right click or a Control-click opens the menu; any other press, VoiceOver's
// included, toggles the panel.
- (void)statusItemPressed:(NSStatusBarButton *)sender {
	NSEvent *event = NSApp.currentEvent;
	BOOL wantsMenu = event.type == NSEventTypeRightMouseDown ||
		(event.type == NSEventTypeLeftMouseDown && (event.modifierFlags & NSEventModifierFlagControl) != 0);
	// A transient popover can close on the very press that was meant to close
	// it, before this action runs.
	BOOL closedByThisPress = event != nil && event == panelClosedBy;
	panelClosedBy = nil;
	if (wantsMenu) {
		[popover performClose:nil];
		// The system places and highlights a status item's menu only while the
		// item holds it, and while it does, a click never reaches this action.
		statusItem.menu = statusMenu;
		[sender performClick:nil];
		statusItem.menu = nil;
		return;
	}
	if (popover.shown) {
		[popover performClose:nil];
		return;
	}
	if (closedByThisPress) {
		return;
	}
	goPanelNeedsUpdate();
	[popover showRelativeToRect:sender.bounds ofView:sender preferredEdge:NSRectEdgeMinY];
	// A click on its status item does not activate an accessory app, and an
	// inactive app's transient popover neither takes keys nor closes on a click
	// elsewhere.
	if (@available(macOS 14.0, *)) {
		[NSApp activate];
	} else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
		[NSApp activateIgnoringOtherApps:YES];
#pragma clang diagnostic pop
	}
}

- (void)releaseRetiredPanels {
	[panelRetired removeAllObjects];
}

- (void)refreshPressed:(NSButton *)sender {
	goPanelRefresh();
}

- (void)optionsPressed:(NSButton *)sender {
	CGFloat below = sender.isFlipped ? NSMaxY(sender.bounds) : NSMinY(sender.bounds);
	[optionsMenu popUpMenuPositioningItem:nil atLocation:NSMakePoint(NSMinX(sender.bounds), below) inView:sender];
}

- (void)popoverDidShow:(NSNotification *)notification {
	[panelTimer invalidate];
	panelTimer = [NSTimer scheduledTimerWithTimeInterval:panelRefreshSeconds repeats:YES block:^(NSTimer *timer) {
		goPanelNeedsUpdate();
	}];
}

- (void)popoverWillClose:(NSNotification *)notification {
	panelClosedBy = NSApp.currentEvent;
}

- (void)popoverDidClose:(NSNotification *)notification {
	[panelTimer invalidate];
	panelTimer = nil;
}
@end

static NSColor *toneColor(int tone) {
	switch (tone) {
	case mtToneWarning:
		return NSColor.systemOrangeColor;
	case mtToneCritical:
		return NSColor.systemRedColor;
	case mtToneMuted:
		return NSColor.systemGrayColor;
	default:
		return NSColor.systemGreenColor;
	}
}

// The bar is not an accessibility element: the figure beside it states the
// same reading as text, and the outlook states what the pace mark implies.
@interface MTBarView : NSView
@property(nonatomic) double fill;
@property(nonatomic) double pace;
@property(nonatomic) int tone;
@end

@implementation MTBarView
- (NSSize)intrinsicContentSize {
	return NSMakeSize(NSViewNoIntrinsicMetric, barHeight);
}

- (void)drawRect:(NSRect)dirtyRect {
	NSRect track = self.bounds;
	CGFloat radius = NSHeight(track) / 2;
	[[NSColor.labelColor colorWithAlphaComponent:trackAlpha] setFill];
	[[NSBezierPath bezierPathWithRoundedRect:track xRadius:radius yRadius:radius] fill];
	if (self.fill > 0) {
		NSRect used = track;
		used.size.width = MAX(round(NSWidth(track) * self.fill), NSHeight(track));
		[toneColor(self.tone) setFill];
		[[NSBezierPath bezierPathWithRoundedRect:used xRadius:radius yRadius:radius] fill];
	}
	if (self.pace >= 0) {
		CGFloat x = round(NSWidth(track) * self.pace) - paceWidth / 2;
		x = MIN(MAX(x, 0), NSWidth(track) - paceWidth);
		[NSColor.labelColor setFill];
		NSRectFill(NSMakeRect(x, 0, paceWidth, NSHeight(track)));
	}
}
@end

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
		controller = [MTController new];
		statusMenu = [NSMenu new];
		statusMenu.autoenablesItems = NO;
		statusMenu.delegate = controller;
		optionsMenu = [NSMenu new];
		optionsMenu.autoenablesItems = NO;
		optionsMenu.delegate = controller;

		statusItem = [NSStatusBar.systemStatusBar statusItemWithLength:NSSquareStatusItemLength];
		statusItem.button.target = controller;
		statusItem.button.action = @selector(statusItemPressed:);
		[statusItem.button sendActionOn:NSEventMaskLeftMouseDown | NSEventMaskRightMouseDown];

		panelContainer = [NSView new];
		panelRetired = [NSMutableArray new];
		NSViewController *content = [NSViewController new];
		content.view = panelContainer;
		popover = [NSPopover new];
		popover.behavior = NSPopoverBehaviorTransient;
		popover.contentViewController = content;
		popover.delegate = controller;
	}
	return true;
}

void mtRun(void) {
	[NSApp run];
	@autoreleasepool {
		[NSStatusBar.systemStatusBar removeStatusItem:statusItem];
		[NSObject cancelPreviousPerformRequestsWithTarget:controller];
		statusItem = nil;
		popover = nil;
		panelClosedBy = nil;
		panelRetired = nil;
		panelContainer = nil;
		statusMenu = nil;
		optionsMenu = nil;
		controller = nil;
	}
}

// stop: takes effect only after the run loop handles one more event.
void mtStop(void) {
	[statusMenu cancelTrackingWithoutAnimation];
	[optionsMenu cancelTrackingWithoutAnimation];
	[popover close];
	[panelTimer invalidate];
	panelTimer = nil;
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

bool mtPanelShown(void) {
	return popover.shown;
}

void mtPanelBegin(void) {
	panelBuilding = [NSStackView new];
	panelBuilding.orientation = NSUserInterfaceLayoutOrientationVertical;
	panelBuilding.alignment = NSLayoutAttributeLeading;
	panelBuilding.spacing = rowSpacing;
	panelBuilding.edgeInsets = NSEdgeInsetsMake(panelInset, panelInset, panelInset, panelInset);
	panelLastRow = nil;
	panelSpacingAfterLast = 0;
}

static NSTextField *panelLabel(NSString *string, NSFont *font, NSColor *color) {
	NSTextField *field = [NSTextField labelWithString:string];
	field.font = font;
	field.textColor = color;
	field.lineBreakMode = NSLineBreakByTruncatingTail;
	return field;
}

// The value keeps its place flush right and the label truncates first.
static NSView *panelColumns(NSTextField *label, NSTextField *value) {
	if (value == nil) {
		return label;
	}
	NSLayoutConstraintOrientation across = NSLayoutConstraintOrientationHorizontal;
	[label setContentHuggingPriority:NSLayoutPriorityDefaultLow forOrientation:across];
	[label setContentCompressionResistancePriority:NSLayoutPriorityDefaultLow forOrientation:across];
	[value setContentHuggingPriority:NSLayoutPriorityDefaultHigh forOrientation:across];
	[value setContentCompressionResistancePriority:NSLayoutPriorityDefaultHigh forOrientation:across];
	NSStackView *row = [NSStackView stackViewWithViews:@[ label, value ]];
	row.orientation = NSUserInterfaceLayoutOrientationHorizontal;
	row.distribution = NSStackViewDistributionFill;
	row.alignment = NSLayoutAttributeFirstBaseline;
	row.spacing = columnGap / 2;
	return row;
}

// Spacing between two rows is the larger of what each asks for.
static void addPanelRow(NSView *row, CGFloat before, CGFloat after) {
	if (panelLastRow != nil) {
		[panelBuilding setCustomSpacing:MAX(before, panelSpacingAfterLast) afterView:panelLastRow];
	}
	[panelBuilding addArrangedSubview:row];
	[row.widthAnchor constraintEqualToConstant:panelWidth - 2 * panelInset].active = YES;
	panelLastRow = row;
	panelSpacingAfterLast = after;
}

static void addPanelDivider(void) {
	NSBox *divider = [NSBox new];
	divider.boxType = NSBoxSeparator;
	addPanelRow(divider, groupSpacing, groupSpacing);
}

void mtPanelAddLine(int kind, const char *label, long labelLength, const char *value, long valueLength,
	bool hasBar, double fill, double pace, int tone) {
	if (panelBuilding == nil) {
		return;
	}
	@autoreleasepool {
		NSString *left = text(label, labelLength);
		NSString *right = text(value, valueLength);
		CGFloat small = NSFont.smallSystemFontSize;
		NSFont *regular = [NSFont systemFontOfSize:12];
		NSFont *medium = [NSFont systemFontOfSize:12 weight:NSFontWeightMedium];
		NSTextField *detail = nil;

		switch (kind) {
		case mtPanelDivider:
			addPanelDivider();
			break;
		case mtPanelHeader:
		case mtPanelTitle: {
			NSFont *font = [NSFont systemFontOfSize:13 weight:NSFontWeightSemibold];
			if (right.length > 0) {
				detail = panelLabel(right, [NSFont systemFontOfSize:small], NSColor.secondaryLabelColor);
			}
			addPanelRow(panelColumns(panelLabel(left, font, NSColor.labelColor), detail), rowSpacing, rowSpacing);
			break;
		}
		case mtPanelCaption: {
			NSTextField *caption = [NSTextField wrappingLabelWithString:left];
			caption.font = [NSFont systemFontOfSize:small];
			caption.textColor = NSColor.secondaryLabelColor;
			caption.selectable = NO;
			caption.preferredMaxLayoutWidth = panelWidth - 2 * panelInset;
			addPanelRow(caption, rowSpacing, rowSpacing);
			break;
		}
		case mtPanelOutlook:
			if (right.length > 0) {
				detail = panelLabel(right, regular, NSColor.labelColor);
			}
			addPanelRow(panelColumns(panelLabel(left, medium, NSColor.labelColor), detail), rowSpacing, rowSpacing);
			break;
		case mtPanelMeter: {
			if (right.length > 0) {
				detail = panelLabel(right, [NSFont monospacedDigitSystemFontOfSize:12 weight:NSFontWeightMedium],
					NSColor.labelColor);
			}
			addPanelRow(panelColumns(panelLabel(left, regular, NSColor.labelColor), detail), rowSpacing,
				hasBar ? barGap : rowSpacing);
			if (hasBar) {
				MTBarView *bar = [MTBarView new];
				bar.fill = fill;
				bar.pace = pace;
				bar.tone = tone;
				addPanelRow(bar, barGap, rowSpacing);
			}
			break;
		}
		}
	}
}

void mtPanelEnd(const char *refresh, long refreshLength, const char *options, long optionsLength) {
	if (panelBuilding == nil) {
		return;
	}
	@autoreleasepool {
		addPanelDivider();
		NSButton *refreshButton = [NSButton buttonWithTitle:text(refresh, refreshLength)
		                                             target:controller
		                                             action:@selector(refreshPressed:)];
		NSButton *optionsButton = [NSButton buttonWithTitle:text(options, optionsLength)
		                                             target:controller
		                                             action:@selector(optionsPressed:)];
		NSStackView *buttons = [NSStackView new];
		buttons.orientation = NSUserInterfaceLayoutOrientationHorizontal;
		[buttons addView:refreshButton inGravity:NSStackViewGravityLeading];
		[buttons addView:optionsButton inGravity:NSStackViewGravityTrailing];
		addPanelRow(buttons, groupSpacing, rowSpacing);

		NSStackView *built = panelBuilding;
		panelBuilding = nil;
		panelLastRow = nil;
		built.translatesAutoresizingMaskIntoConstraints = NO;
		// Pinned on two edges only, the stack keeps its own size while the
		// popover animates to it, so no required constraint can conflict.
		popover.contentSize = NSMakeSize(panelWidth, ceil(built.fittingSize.height));
		for (NSView *old in [panelContainer.subviews copy]) {
			[old removeFromSuperview];
			[panelRetired addObject:old];
		}
		[controller performSelector:@selector(releaseRetiredPanels)
		                 withObject:nil
		                 afterDelay:0
		                    inModes:@[ NSDefaultRunLoopMode ]];
		[panelContainer addSubview:built];
		[NSLayoutConstraint activateConstraints:@[
			[built.leadingAnchor constraintEqualToAnchor:panelContainer.leadingAnchor],
			[built.topAnchor constraintEqualToAnchor:panelContainer.topAnchor],
		]];
	}
}
