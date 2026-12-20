// macOS 界面：一个贴着菜单栏右侧的玻璃面板（参考系统控制中心的 Wi-Fi 面板）。
//
// 设计目标只有两条：
//   1. 一眼看清「现在加不加速、哪几项开着」——总开关 + 分组开关 + 一行状态；
//   2. 操作直接落到现有动作上（系统代理 / 无 SNI 反代 / 服务组 / 自启 / 自检 / 配置 / 退出）。
//
// 面板背景按系统能力选择：macOS 26+ 是真正的 Liquid Glass（NSGlassEffectView），
// 更早的系统退回 NSVisualEffectView 的 HUD 深色玻璃；文字与开关全部用系统控件。
// 固定深色外观，是为了和截图里的 Liquid Glass 观感一致。

#import <Cocoa/Cocoa.h>
#import <QuartzCore/QuartzCore.h>
#include <stdatomic.h>
#import "window_darwin.h"

// 由 Go 导出（见 window_darwin.go）。
extern void tongtuUIMaster(int on);
extern void tongtuUIToggle(int toggle, int on);
extern void tongtuUIAction(int action);

static const CGFloat TTWidth = 304.0;
static const CGFloat TTHeight = 450.0;
static const CGFloat TTPad = 16.0;
static const CGFloat TTShadowPad = 16.0;

static void tt_hide_locked(BOOL animated);

static NSWindow *gWindow;
static NSView *gContent;            // 控件容器（flipped）；玻璃背景在这里面或者包着它
static _Atomic int gUIReady;        // 主队列已接管 AppKit：对话框可以同步切主线程
static BOOL gHiding;                // 收起动画进行中：避免动画结束把刚打开的面板又关掉
static int gModalCount;             // 原生对话框嵌套计数：>0 时失焦不要收起面板
static NSTimeInterval gAutoHideAt; // 最近一次「点面板外面自动收起」的时间
static NSPoint gAnchor;            // 菜单栏图标的点击位置：面板水平对齐到它下方
static BOOL gHasAnchor;
static NSTextField *gStateLabel;
static NSTextField *gDetailLabel;
static NSSwitch *gMasterSwitch;
static NSSwitch *gSysSwitch;
static NSSwitch *gMitmSwitch;
static NSSwitch *gSteamSwitch;
static NSSwitch *gGitHubSwitch;
static NSSwitch *gAutoSwitch;
static NSView *gDot;

@interface TTFlippedView : NSView
@end
@implementation TTFlippedView
- (BOOL)isFlipped {
	return YES;
}
@end

@interface TTDot : NSView
@property(nonatomic, strong) NSColor *color;
@end
@implementation TTDot
- (void)drawRect:(NSRect)dirtyRect {
	NSColor *c = self.color ?: [NSColor tertiaryLabelColor];
	[c setFill];
	[[NSBezierPath bezierPathWithOvalInRect:NSInsetRect(self.bounds, 1.0, 1.0)] fill];
}
@end

// 无边框窗口默认不能成为 key window，那样开关、按钮都点不了。
@interface TTWindow : NSWindow
@end
@implementation TTWindow
- (BOOL)canBecomeKeyWindow {
	return YES;
}
- (BOOL)canBecomeMainWindow {
	return NO;
}
// Esc 收起，和系统弹出面板一致。
- (void)keyDown:(NSEvent *)event {
	if (event.keyCode == 53) {
		tt_hide_locked(YES);
		return;
	}
	[super keyDown:event];
}
@end

// 点面板外面（窗口失焦）就收起，行为与系统弹出面板一致。
@interface TTWindowDelegate : NSObject <NSWindowDelegate>
@end
@implementation TTWindowDelegate
- (void)windowDidResignKey:(NSNotification *)note {
	if (gModalCount > 0) {
		return; // 自己的对话框抢了焦点：面板留在原地，关掉对话框后继续用
	}
	if (gWindow != nil && gWindow.isVisible) {
		gAutoHideAt = [NSDate timeIntervalSinceReferenceDate];
		tt_hide_locked(YES);
	}
}
@end

// 动作行：平时完全透明，鼠标划过 / 按下时在身后铺一块淡淡的圆角高光，
// 和系统控制中心的行反馈一致（面板本身是玻璃，行不再额外加底色）。
@interface TTRowButton : NSButton
@property(nonatomic, strong) NSTrackingArea *ttTracking;
@property(nonatomic) BOOL ttHovering;
@end
@implementation TTRowButton
- (void)updateTrackingAreas {
	[super updateTrackingAreas];
	if (self.ttTracking != nil) {
		[self removeTrackingArea:self.ttTracking];
	}
	self.ttTracking = [[NSTrackingArea alloc]
	    initWithRect:self.bounds
	         options:NSTrackingMouseEnteredAndExited | NSTrackingActiveInKeyWindow |
	                 NSTrackingInVisibleRect
	           owner:self
	        userInfo:nil];
	[self addTrackingArea:self.ttTracking];
}
- (void)mouseEntered:(NSEvent *)event {
	self.ttHovering = YES;
	[self setNeedsDisplay:YES];
	[super mouseEntered:event];
}
- (void)mouseExited:(NSEvent *)event {
	self.ttHovering = NO;
	[self setNeedsDisplay:YES];
	[super mouseExited:event];
}
- (void)drawRect:(NSRect)dirtyRect {
	if (self.ttHovering || self.highlighted) {
		CGFloat alpha = self.highlighted ? 0.12 : 0.065;
		[[[NSColor labelColor] colorWithAlphaComponent:alpha] setFill];
		[[NSBezierPath bezierPathWithRoundedRect:NSInsetRect(self.bounds, 0.0, 1.0)
		                                 xRadius:14.0
		                                 yRadius:14.0] fill];
	}
	[super drawRect:dirtyRect];
}
@end

// 外围 1px 细边框：对齐系统 Wi-Fi 弹出面板的边缘描边，浅/深色自动切换。
@interface TTBorderView : NSView
@property(nonatomic) CGFloat radius;
@end
@implementation TTBorderView
- (NSView *)hitTest:(NSPoint)point {
	return nil;
}
- (void)viewDidChangeEffectiveAppearance {
	[super viewDidChangeEffectiveAppearance];
	[self setNeedsDisplay:YES];
}
- (void)drawRect:(NSRect)dirtyRect {
	BOOL dark = NO;
	if (@available(macOS 10.14, *)) {
		NSAppearanceName match = [self.effectiveAppearance
		    bestMatchFromAppearancesWithNames:@[ NSAppearanceNameAqua, NSAppearanceNameDarkAqua ]];
		dark = [match isEqualToString:NSAppearanceNameDarkAqua];
	}
	NSColor *stroke = dark ? [NSColor colorWithWhite:1.0 alpha:0.18]
	                       : [NSColor colorWithWhite:0.0 alpha:0.16];
	[stroke setStroke];
	NSBezierPath *path = [NSBezierPath bezierPathWithRoundedRect:NSInsetRect(self.bounds, 0.5, 0.5)
	                                                     xRadius:self.radius - 0.5
	                                                     yRadius:self.radius - 0.5];
	path.lineWidth = 1.0;
	[path stroke];
}
@end

@interface TTTarget : NSObject
- (void)switchChanged:(id)sender;
- (void)rowClicked:(id)sender;
@end
@implementation TTTarget
- (void)switchChanged:(id)sender {
	NSControl *c = (NSControl *)sender;
	BOOL on = c.integerValue == NSControlStateValueOn;
	if (c == gMasterSwitch) {
		tongtuUIMaster(on ? 1 : 0);
		return;
	}
	tongtuUIToggle((int)c.tag, on ? 1 : 0);
}
- (void)rowClicked:(id)sender {
	tongtuUIAction((int)((NSControl *)sender).tag);
	tt_hide_locked(YES); // 选完一项就收起，和系统弹出菜单一致
}
@end

static TTTarget *gTarget;
static TTWindowDelegate *gDelegate;

static NSString *tt_ns(const char *s) {
	if (s == NULL) {
		return @"";
	}
	NSString *str = [NSString stringWithUTF8String:s];
	if (str != nil) {
		return str;
	}
	// 非法 UTF-8 字节序列兜底，防止返回 nil 赋值给 NSAlert / NSTextField 抛出 NSInvalidArgumentException
	NSString *fallback = [[NSString alloc] initWithBytes:s
	                                              length:strlen(s)
	                                            encoding:NSISOLatin1StringEncoding];
	return fallback ?: @"";
}

static NSTextField *tt_label(NSString *text, CGFloat size, NSColor *color, BOOL bold) {
	NSTextField *f = [NSTextField labelWithString:text];
	f.font = bold ? [NSFont systemFontOfSize:size weight:NSFontWeightSemibold]
	              : [NSFont systemFontOfSize:size];
	f.textColor = color;
	f.lineBreakMode = NSLineBreakByTruncatingTail;
	return f;
}

static void tt_place(NSView *v, CGFloat x, CGFloat y, CGFloat w, CGFloat h) {
	v.frame = NSMakeRect(x, y, w, h);
}

static void tt_separator(NSView *parent, CGFloat y) {
	NSBox *sep = [[NSBox alloc] initWithFrame:NSMakeRect(TTPad, y, TTWidth - 2 * TTPad, 1.0)];
	sep.boxType = NSBoxSeparator;
	[parent addSubview:sep];
}

static NSSwitch *tt_switch(NSView *parent, CGFloat y, NSInteger tag) {
	NSSwitch *s = [[NSSwitch alloc]
	    initWithFrame:NSMakeRect(TTWidth - TTPad - 38.0, y + 6.0, 38.0, 22.0)];
	s.target = gTarget;
	s.action = @selector(switchChanged:);
	s.tag = tag;
	s.state = NSControlStateValueOff;
	[parent addSubview:s];
	return s;
}

// 一行「名称 + 右侧开关」。所有开关行共用同一套基线。
static NSSwitch *tt_toggle_row(NSView *parent, NSString *title, CGFloat labelY, NSInteger tag) {
	NSTextField *label = tt_label(title, 13.0, [NSColor labelColor], NO);
	tt_place(label, TTPad, labelY, TTWidth - 2 * TTPad - 46.0, 18.0);
	[parent addSubview:label];
	NSSwitch *s = tt_switch(parent, labelY - 8.0, tag);
	[s setAccessibilityLabel:title];
	return s;
}

static void tt_action_row(NSView *parent, NSString *title, CGFloat y, NSInteger action) {
	TTRowButton *b = [[TTRowButton alloc]
	    initWithFrame:NSMakeRect(TTPad - 8.0, y, TTWidth - 2 * (TTPad - 8.0), 30.0)];
	b.bordered = NO;
	b.bezelStyle = NSBezelStyleRegularSquare;
	b.alignment = NSTextAlignmentLeft;
	b.imagePosition = NSNoImage;
	NSMutableParagraphStyle *ps = [[NSMutableParagraphStyle alloc] init];
	ps.firstLineHeadIndent = 8.0;
	b.attributedTitle = [[NSAttributedString alloc]
	    initWithString:title
	        attributes:@{
		        NSFontAttributeName : [NSFont systemFontOfSize:13.0],
		        NSForegroundColorAttributeName : [NSColor labelColor],
		        NSParagraphStyleAttributeName : ps,
	        }];
	b.target = gTarget;
	b.action = @selector(rowClicked:);
	b.tag = action;
	[parent addSubview:b];
}

static const CGFloat TTCornerRadius = 22.0;

static void tt_apply_smooth_corners(CALayer *layer, CGFloat radius) {
	if (layer == nil) {
		return;
	}
	layer.cornerRadius = radius;
	if (@available(macOS 10.15, *)) {
		layer.cornerCurve = kCACornerCurveContinuous;
	}
	layer.masksToBounds = YES;
}

static NSImage *tt_round_mask(CGFloat radius) {
	CGFloat size = radius * 2.0 + 4.0;
	NSImage *img = [NSImage imageWithSize:NSMakeSize(size, size)
	                              flipped:NO
	                       drawingHandler:^BOOL(NSRect rect) {
		                       [[NSColor blackColor] setFill];
		                       [[NSBezierPath bezierPathWithRoundedRect:rect
		                                                        xRadius:radius
		                                                        yRadius:radius] fill];
		                       return YES;
	                       }];
	CGFloat cap = radius + 1.0;
	img.capInsets = NSEdgeInsetsMake(cap, cap, cap, cap);
	img.resizingMode = NSImageResizingModeStretch;
	return img;
}

@interface TTVisualEffectView : NSVisualEffectView
@end
@implementation TTVisualEffectView
- (void)tt_updateBorder {
	BOOL dark = NO;
	if (@available(macOS 10.14, *)) {
		NSAppearanceName match = [self.effectiveAppearance
		    bestMatchFromAppearancesWithNames:@[ NSAppearanceNameAqua, NSAppearanceNameDarkAqua ]];
		dark = [match isEqualToString:NSAppearanceNameDarkAqua];
	}
	self.layer.borderColor = dark ? [[NSColor colorWithWhite:1.0 alpha:0.14] CGColor]
	                              : [[NSColor colorWithWhite:0.0 alpha:0.10] CGColor];
}
- (void)viewDidChangeEffectiveAppearance {
	[super viewDidChangeEffectiveAppearance];
	[self tt_updateBorder];
}
@end

// 背景玻璃。macOS 26 起系统有真正的 Liquid Glass（NSGlassEffectView）：用
// NSClassFromString 在运行时探测，老系统 / 老 SDK 编译出来仍回退到随系统明暗变化的磨砂玻璃。
static NSView *tt_background(NSRect frame) {
	Class glassClass = NSClassFromString(@"NSGlassEffectView");
	if (glassClass != Nil) {
		@try {
			id glass = [[glassClass alloc] initWithFrame:frame];
			if (glass != nil) {
				@try {
					[glass setValue:@(TTCornerRadius) forKey:@"cornerRadius"];
				} @catch (NSException *ignored) {
				}
				@try {
					[glass setValue:@(0) forKey:@"style"]; // Regular：原生 Liquid Glass 折射与边缘高光
				} @catch (NSException *ignored) {
				}
				((NSView *)glass).wantsLayer = YES;
				tt_apply_smooth_corners(((NSView *)glass).layer, TTCornerRadius);
				if ([glass respondsToSelector:NSSelectorFromString(@"setEffectIsInteractive:")]) {
					@try {
						[glass setValue:@YES forKey:@"effectIsInteractive"];
					} @catch (NSException *ignored) {
					}
				}
				return glass;
			}
		} @catch (NSException *ignored) {
		}
	}
	TTVisualEffectView *v = [[TTVisualEffectView alloc] initWithFrame:frame];
	v.material = NSVisualEffectMaterialPopover;
	v.blendingMode = NSVisualEffectBlendingModeBehindWindow;
	v.state = NSVisualEffectStateActive;
	v.maskImage = tt_round_mask(TTCornerRadius);
	v.wantsLayer = YES;
	tt_apply_smooth_corners(v.layer, TTCornerRadius);
	v.layer.borderWidth = 0.5;
	[v tt_updateBorder];
	return v;
}

static void tt_build(void) {
	if (gWindow != nil) {
		return;
	}
	gTarget = [[TTTarget alloc] init];
	gDelegate = [[TTWindowDelegate alloc] init];

	NSRect winRect = NSMakeRect(0, 0, TTWidth + 2 * TTShadowPad, TTHeight + 2 * TTShadowPad);
	NSRect panelRect = NSMakeRect(TTShadowPad, TTShadowPad, TTWidth, TTHeight);
	NSRect bounds = NSMakeRect(0, 0, TTWidth, TTHeight);

	TTFlippedView *root = [[TTFlippedView alloc] initWithFrame:winRect];
	root.wantsLayer = YES;
	root.layer.masksToBounds = NO;

	// 用独立的圆角阴影容器包住玻璃视图，并关闭 NSWindow 自带阴影，
	// 彻底消除 WindowServer 对无边框玻璃窗口绘制的矩形阴影外框。
	NSView *shadowHost = [[NSView alloc] initWithFrame:panelRect];
	shadowHost.wantsLayer = YES;
	shadowHost.layer.masksToBounds = NO;
	shadowHost.layer.shadowColor = [[NSColor blackColor] CGColor];
	shadowHost.layer.shadowOpacity = 0.24f;
	shadowHost.layer.shadowRadius = 12.0;
	shadowHost.layer.shadowOffset = NSMakeSize(0.0, -4.0);
	CGPathRef shadowPath = CGPathCreateWithRoundedRect(bounds, TTCornerRadius, TTCornerRadius, NULL);
	shadowHost.layer.shadowPath = shadowPath;
	CGPathRelease(shadowPath);
	[root addSubview:shadowHost];

	TTFlippedView *content = [[TTFlippedView alloc] initWithFrame:bounds];
	content.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
	gContent = content;

	NSView *glass = tt_background(bounds);
	glass.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
	if ([glass respondsToSelector:NSSelectorFromString(@"setContentView:")]) {
		[glass setValue:content forKey:@"contentView"];
	} else {
		content.wantsLayer = YES;
		tt_apply_smooth_corners(content.layer, TTCornerRadius);
		[glass addSubview:content];
	}
	[shadowHost addSubview:glass];

	TTBorderView *border = [[TTBorderView alloc] initWithFrame:bounds];
	border.radius = TTCornerRadius;
	border.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
	[shadowHost addSubview:border];

	NSTextField *title = tt_label(@"通途", 14.0, [NSColor labelColor], YES);
	tt_place(title, TTPad, 14.0, 180.0, 19.0);
	[content addSubview:title];

	gMasterSwitch = tt_switch(content, 7.0, 0);
	gMasterSwitch.toolTip = @"全部加速：关闭后暂停系统代理与无 SNI 反代，进程继续待命";
	[gMasterSwitch setAccessibilityLabel:@"全部加速"];

	gDot = [[TTDot alloc] initWithFrame:NSMakeRect(TTPad + 1.0, 42.0, 8.0, 8.0)];
	((TTDot *)gDot).color = [NSColor systemGreenColor];
	[content addSubview:gDot];

	gStateLabel = tt_label(@"运行中", 11.5, [NSColor secondaryLabelColor], NO);
	tt_place(gStateLabel, TTPad + 14.0, 37.0, TTWidth - 2 * TTPad - 14.0, 16.0);
	[content addSubview:gStateLabel];

	// 第二行详情（流量 / 隧道 / 运行时长）：只留一行，超出省略，面板不因内容跳动。
	gDetailLabel = tt_label(@"", 11.0, [NSColor secondaryLabelColor], NO);
	tt_place(gDetailLabel, TTPad, 55.0, TTWidth - 2 * TTPad, 15.0);
	[content addSubview:gDetailLabel];

	tt_separator(content, 76.0);

	gSysSwitch = tt_toggle_row(content, @"系统代理", 92.0, TT_TOGGLE_SYS);
	gSysSwitch.toolTip = @"接管浏览器等走系统代理的程序，无需管理员权限";

	gMitmSwitch = tt_toggle_row(content, @"无 SNI 反代", 126.0, TT_TOGGLE_MITM);
	gMitmSwitch.toolTip = @"本地解密被 SNI 封锁的域名，首次打开需要安装根证书";

	tt_separator(content, 160.0);

	NSTextField *section = tt_label(@"加速服务", 11.5, [NSColor secondaryLabelColor], YES);
	tt_place(section, TTPad, 166.0, 200.0, 16.0);
	[content addSubview:section];

	gSteamSwitch = tt_toggle_row(content, @"加速 Steam", 192.0, TT_TOGGLE_STEAM);
	gSteamSwitch.toolTip = @"steamcommunity.com、store.steampowered.com 等";

	gGitHubSwitch = tt_toggle_row(content, @"加速 GitHub", 226.0, TT_TOGGLE_GITHUB);
	gGitHubSwitch.toolTip = @"github.com、raw.githubusercontent.com 等";

	tt_separator(content, 262.0);

	gAutoSwitch = tt_toggle_row(content, @"开机自启", 277.0, TT_TOGGLE_AUTO);
	gAutoSwitch.toolTip = @"登录时自动启动通途（LaunchAgent，无需管理员）";

	tt_separator(content, 311.0);

	tt_action_row(content, @"自检", 317.0, TT_ACTION_SELFTEST);
	tt_action_row(content, @"打开配置文件", 347.0, TT_ACTION_CONFIG);
	tt_action_row(content, @"复制代理地址", 377.0, TT_ACTION_COPY);
	tt_action_row(content, @"退出", 407.0, TT_ACTION_QUIT);

	gWindow = [[TTWindow alloc] initWithContentRect:winRect
	                                      styleMask:NSWindowStyleMaskBorderless
	                                        backing:NSBackingStoreBuffered
	                                          defer:NO];
	gWindow.opaque = NO;
	gWindow.backgroundColor = [NSColor clearColor];
	gWindow.hasShadow = NO;
	gWindow.level = NSStatusWindowLevel;
	gWindow.collectionBehavior =
	    NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary;
	gWindow.releasedWhenClosed = NO;
	gWindow.animationBehavior = NSWindowAnimationBehaviorUtilityWindow;
	gWindow.title = @"通途";
	gWindow.delegate = gDelegate;
	gWindow.contentView = root;
}

// 查找本应用的菜单栏图标窗口（NSStatusBarWindow）在屏幕上的矩形。
// 刚启动尚未点击时也能拿到真实图标位置，不再飘到屏幕最右上角。
static BOOL tt_status_item_rect(NSRect *outRect) {
	NSRect fallback = NSZeroRect;
	BOOL found = NO;
	for (NSWindow *w in [NSApp windows]) {
		if (!w.isVisible || w == gWindow) {
			continue;
		}
		NSString *cls = NSStringFromClass([w class]);
		if ([cls containsString:@"StatusBar"] && w.frame.size.width > 0 && w.frame.size.height > 0) {
			if (gHasAnchor && NSPointInRect(gAnchor, w.frame)) {
				*outRect = w.frame;
				return YES;
			}
			if (!found) {
				fallback = w.frame;
				found = YES;
			}
		}
	}
	if (found) {
		*outRect = fallback;
		return YES;
	}
	return NO;
}

static void tt_show_locked(void) {
	tt_build();
	NSRect iconRect = NSZeroRect;
	BOOL hasIcon = tt_status_item_rect(&iconRect);
	if (!hasIcon && gHasAnchor) {
		iconRect = NSMakeRect(gAnchor.x - 14.0, gAnchor.y, 28.0, 24.0);
		hasIcon = YES;
	}

	NSScreen *screen = [NSScreen mainScreen];
	NSPoint anchorPt = hasIcon ? NSMakePoint(NSMidX(iconRect), NSMidY(iconRect)) : gAnchor;
	if (hasIcon || gHasAnchor) {
		for (NSScreen *s in [NSScreen screens]) {
			if (NSPointInRect(anchorPt, s.frame)) {
				screen = s;
				break;
			}
		}
	}
	if (screen == nil) {
		screen = [[NSScreen screens] firstObject];
	}
	if (screen != nil) {
		NSRect vf = screen.visibleFrame;
		NSRect f = gWindow.frame;
		CGFloat margin = 8.0;
		CGFloat maxX = NSMaxX(vf) - TTWidth - margin;
		CGFloat minX = NSMinX(vf) + margin;
		CGFloat x = maxX;
		if (hasIcon) {
			// 与 macOS 系统菜单栏图标一致：默认面板左上角对齐图标左边缘；
			// 若右侧空间不足，则翻转为面板右上角对齐图标右边缘（如系统 Wi-Fi 面板）。
			x = NSMinX(iconRect);
			if (x + TTWidth > NSMaxX(vf) - margin) {
				x = NSMaxX(iconRect) - TTWidth;
			}
		}
		f.origin.x = MAX(minX, MIN(x, maxX)) - TTShadowPad;
		CGFloat minY = NSMinY(vf) + margin;
		CGFloat maxY = NSMaxY(vf) - TTHeight - 5.0;
		CGFloat y = MAX(minY, maxY);
		f.origin.y = y - TTShadowPad;
		[gWindow setFrame:f display:YES];
	}
	// 面板收起时不会收到 mouseExited，重新打开前先清掉上一次的悬停高亮。
	for (NSView *v in gContent.subviews) {
		if ([v isKindOfClass:[TTRowButton class]]) {
			((TTRowButton *)v).ttHovering = NO;
			[v setNeedsDisplay:YES];
		}
	}
	gHiding = NO;
	if (!gWindow.isVisible) {
		gWindow.alphaValue = 0.0;
	}
	[NSApp activateIgnoringOtherApps:YES];
	[gWindow makeKeyAndOrderFront:nil];
	[gWindow makeFirstResponder:gContent]; // 焦点留给面板本身：不把焦点圈画在某一行上
	if (gWindow.alphaValue < 1.0) {
		[NSAnimationContext runAnimationGroup:^(NSAnimationContext *ctx) {
			ctx.duration = 0.14;
			ctx.timingFunction =
			    [CAMediaTimingFunction functionWithName:kCAMediaTimingFunctionEaseOut];
			gWindow.animator.alphaValue = 1.0;
		}
		    completionHandler:^{
			    if (!gHiding) {
				    gWindow.alphaValue = 1.0;
			    }
		    }];
	}
}

// 收起面板。动画期间如果又点了菜单栏图标（tt_show_locked 会把 gHiding 清掉），
// 动画结束就不再执行 orderOut，避免「刚打开又被上一条收起动画关掉」。
static void tt_hide_locked(BOOL animated) {
	if (gWindow == nil || !gWindow.isVisible) {
		return;
	}
	if (!animated) {
		gWindow.alphaValue = 1.0;
		[gWindow orderOut:nil];
		return;
	}
	if (gHiding) {
		return;
	}
	gHiding = YES;
	[NSAnimationContext runAnimationGroup:^(NSAnimationContext *ctx) {
		ctx.duration = 0.10;
		gWindow.animator.alphaValue = 0.0;
	}
	    completionHandler:^{
		    if (!gHiding) {
			    return;
		    }
		    gHiding = NO;
		    gWindow.alphaValue = 1.0;
		    [gWindow orderOut:nil];
	    }];
}

void tt_ui_init(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		[NSApplication sharedApplication];
		[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
		tt_build();
		atomic_store(&gUIReady, 1);
	});
}

void tt_ui_close(void) {
	// 立即清零就绪标志，防止退出瞬间后台 goroutine 调 tt_alert 在已停止的主队列上 dispatch_sync 死锁。
	atomic_store(&gUIReady, 0);
	dispatch_async(dispatch_get_main_queue(), ^{
		if (gWindow != nil) {
			tt_hide_locked(NO);
		}
	});
}

int tt_ui_ready(void) { return atomic_load(&gUIReady) ? 1 : 0; }

// 原生对话框：从任意 goroutine 同步切到主线程，等用户点完再返回。
// 界面主循环没起来时 Go 侧不会走到这里（改用 osascript），所以 dispatch_sync 安全。
int tt_alert(const char *title, const char *msg, int yes_no, int style) {
	NSString *t = tt_ns(title);
	NSString *m = tt_ns(msg);
	__block NSInteger code = 0;
	void (^show)(void) = ^{
		[NSApplication sharedApplication];
		NSAlert *alert = [[NSAlert alloc] init];
		alert.messageText = t;
		alert.informativeText = m;
		switch (style) {
		case 1:
			alert.alertStyle = NSAlertStyleCritical;
			break;
		case 2:
			alert.alertStyle = NSAlertStyleInformational;
			break;
		default:
			alert.alertStyle = NSAlertStyleWarning;
			break;
		}
		if (yes_no) {
			[alert addButtonWithTitle:@"确定"];
			NSButton *cancel = [alert addButtonWithTitle:@"取消"];
			cancel.keyEquivalent = @"\e"; // Esc = 取消，和系统对话框一致
		} else {
			[alert addButtonWithTitle:@"好"];
		}
		alert.window.level = NSFloatingWindowLevel;
		[NSApp activateIgnoringOtherApps:YES];
		BOOL panelWasVisible = gWindow != nil && gWindow.isVisible && !gHiding;
		gModalCount++;
		NSModalResponse r = [alert runModal];
		if (gModalCount > 0) {
			gModalCount--;
		}
		if (panelWasVisible && gWindow != nil && !gHiding) {
			// 对话框关掉后把焦点还给面板，失焦收起与 Esc 继续有效。
			[gWindow makeKeyAndOrderFront:nil];
			[gWindow makeFirstResponder:gContent];
		}
		if (yes_no) {
			code = (r == NSAlertFirstButtonReturn) ? 6 : 0;
		} else {
			code = 1;
		}
	};
	if ([NSThread isMainThread]) {
		show();
	} else {
		dispatch_sync(dispatch_get_main_queue(), show);
	}
	return (int)code;
}

void tt_ui_show(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		gHasAnchor = NO;
		tt_show_locked();
	});
}

static void tt_toggle_locked(void) {
	if (gWindow != nil && gWindow.isVisible) {
		tt_hide_locked(YES);
		return;
	}
	// 点菜单栏图标会让面板先失焦收起，随后才轮到这次点击：刚收起就当作
	// 「用户是在关面板」，不要再弹回来，这样左键就是真正的开/关。
	NSTimeInterval now = [NSDate timeIntervalSinceReferenceDate];
	if (gAutoHideAt > 0 && now-gAutoHideAt < 0.5) {
		gAutoHideAt = 0;
		return;
	}
	tt_show_locked();
}

void tt_ui_toggle(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		tt_toggle_locked();
	});
}

// 左键点菜单栏图标：记录图标位置，面板出现在它正下方（多屏时跟随所在屏幕）。
void tt_ui_toggle_at_status(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		gAnchor = [NSEvent mouseLocation];
		gHasAnchor = YES;
		tt_toggle_locked();
	});
}

void tt_ui_update(int paused, int level, const char *state, const char *detail,
                  int sysOn, int mitmOn, int steamOn, int githubOn, int autoOn) {
	// 先在调用线程把 C 字符串拷成 NSString：Go 侧调用返回后就会释放缓冲区。
	NSString *stateStr = tt_ns(state);
	NSString *detailStr = tt_ns(detail);
	dispatch_async(dispatch_get_main_queue(), ^{
		tt_build();
		gStateLabel.stringValue = stateStr;
		gDetailLabel.stringValue = detailStr;
		switch (level) {
		case TT_LEVEL_OK:
			((TTDot *)gDot).color = [NSColor systemGreenColor];
			break;
		case TT_LEVEL_DEGRADED:
			((TTDot *)gDot).color = [NSColor systemOrangeColor];
			break;
		default:
			((TTDot *)gDot).color = [NSColor tertiaryLabelColor];
			break;
		}
		[gDot setNeedsDisplay:YES];
		gMasterSwitch.state = paused ? NSControlStateValueOff : NSControlStateValueOn;
		gSysSwitch.state = sysOn ? NSControlStateValueOn : NSControlStateValueOff;
		gMitmSwitch.state = mitmOn ? NSControlStateValueOn : NSControlStateValueOff;
		gSteamSwitch.state = steamOn ? NSControlStateValueOn : NSControlStateValueOff;
		gGitHubSwitch.state = githubOn ? NSControlStateValueOn : NSControlStateValueOff;
		gAutoSwitch.state = autoOn ? NSControlStateValueOn : NSControlStateValueOff;
	});
}
