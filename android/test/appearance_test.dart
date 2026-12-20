import 'dart:io';
import 'dart:ui' as ui;

import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/settings_page.dart';
import 'package:airclip/theme/airclip_theme.dart';
import 'package:airclip/widgets/theme_mode_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

const _viewport = Key('appearance-viewport');
final _output = Platform.environment['AIRCLIP_SCREENSHOT_DIR'] ?? '';

Future<void> _prepareFonts() async {
  if (_output.isEmpty) return;
  final font = File(Platform.environment['AIRCLIP_CJK_FONT'] ?? r'C:\Windows\Fonts\msyh.ttc');
  await (FontLoader('TestCJK')
        ..addFont(font.readAsBytes().then((bytes) => ByteData.sublistView(bytes))))
      .load();
  await (FontLoader('MaterialIcons')
        ..addFont(rootBundle.load('fonts/MaterialIcons-Regular.otf')))
      .load();
  await Directory(_output).create(recursive: true);
}

ThemeData _theme(Color seed, Brightness brightness) {
  final theme = AirClipTheme.build(seed, brightness);
  if (_output.isEmpty) return theme;
  return theme.copyWith(
    textTheme: theme.textTheme.apply(fontFamily: 'TestCJK'),
    appBarTheme: theme.appBarTheme.copyWith(
      titleTextStyle: theme.appBarTheme.titleTextStyle!.copyWith(fontFamily: 'TestCJK'),
    ),
  );
}

Future<void> _verifyPaint(WidgetTester tester, Rect selected, String name) async {
  final boundary = tester.renderObject<RenderRepaintBoundary>(find.byKey(_viewport));
  final scheme = Theme.of(tester.element(find.byType(ThemeModePicker))).colorScheme;
  final pixels = await tester.runAsync(() async {
    final image = await boundary.toImage();
    try {
      if (_output.isNotEmpty) {
        final png = await image.toByteData(format: ui.ImageByteFormat.png);
        await File('$_output/$name.png').writeAsBytes(png!.buffer.asUint8List());
      }
      return await image.toByteData();
    } finally {
      image.dispose();
    }
  });
  final width = boundary.size.width.toInt();
  for (final x in [selected.left + 4, selected.right - 4]) {
    final offset = 4 * (selected.center.dy.floor() * width + x.floor());
    expect(pixels!.getUint32(offset), (scheme.primary.toARGB32() << 8 & 0xffffffff) | 0xff,
        reason: '$name should paint the selection at x=$x');
  }
}

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUpAll(_prepareFonts);
  for (final scale in [1.0, 1.6]) {
    testWidgets('full-width theme selection across resize at $scale', (tester) async {
      tester.view.devicePixelRatio = 1;
      tester.view.physicalSize = const Size(440, 1050);
      addTearDown(tester.view.resetDevicePixelRatio);
      addTearDown(tester.view.resetPhysicalSize);
      var config = AirClipConfig.empty();
      await tester.pumpWidget(RepaintBoundary(
        key: _viewport,
        child: StatefulBuilder(builder: (context, change) {
          return MaterialApp(
            debugShowCheckedModeBanner: false,
            themeMode: config.themeMode,
            theme: _theme(config.seedColor, Brightness.light),
            darkTheme: _theme(config.seedColor, Brightness.dark),
            builder: (context, child) => MediaQuery(
              data: MediaQuery.of(context).copyWith(textScaler: TextScaler.linear(scale)),
              child: child!,
            ),
            home: SettingsPage(
              config: config,
              hasNotificationPermission: true,
              serverBufferConfig: null,
              savingServerBuffer: false,
              onSaveDeviceName: (_) async {},
              onSaveServerSettings: ({required serverUrl, required token}) async {},
              onSaveVpsBufferMb: (_, ttl) async {},
              onScanQr: () {},
              onPastePairingUri: () {},
              onPinShortcut: (_) {},
              onChangeThemeMode: (value) => change(() => config = config.copyWith(themeMode: value)),
              onChangeSeedColor: (color) => change(() => config = config.copyWith(seedColorValue: color.toARGB32())),
              onChoosePinnedDevice: () {},
              onToggleExcludeFromRecents: (_) {},
              onChangeLanTimeout: (_) {},
              onChangeRelayMaxThreads: (_) {},
              onRequestNotificationPermission: () => fail('unexpected permission request'),
            ),
          );
        }),
      ));
      await tester.ensureVisible(find.text('通知与外观'));
      await tester.tap(find.text('通知与外观'));
      await tester.pumpAndSettle();
      for (final width in [320, 360, 379, 380, 412, 800]) {
        final height = width == 800 ? 360 : (scale == 1 ? 800 : 1040);
        tester.view.physicalSize = Size(width.toDouble(), height.toDouble());
        await tester.pumpAndSettle();
        if (width == 800) {
          await tester.ensureVisible(find.byType(ThemeModePicker));
          await tester.pumpAndSettle();
        }
        final rects = [for (final mode in ThemeMode.values) tester.getRect(find.byKey(ValueKey(mode)))];
        final stacked = rects.first.left == rects.last.left;
        if (width == 320 || (scale > 1 && width < 800)) expect(stacked, isTrue);
        if (width == 800 || (scale == 1 && width == 412)) expect(stacked, isFalse);
        for (final rect in rects) {
          expect(rect.width, closeTo(rects.first.width, 0.01));
          expect(rect.height, greaterThanOrEqualTo(48));
          if (stacked) expect(rect.width, closeTo(width - 56, 0.01));
        }
        for (final mode in ThemeMode.values) {
          final tile = find.byKey(ValueKey(mode));
          await tester.tapAt(tester.getRect(tile).centerRight - const Offset(5, 0));
          await tester.pumpAndSettle();
          expect(config.themeMode, mode);
          final selected = tester.getRect(tile);
          final icon = tester.getRect(find.descendant(of: tile, matching: find.byType(Icon)).first);
          expect(icon.left, greaterThanOrEqualTo(selected.left + 11));
          expect(icon.center.dy, closeTo(selected.center.dy, 0.1));
          expect(tester.takeException(), isNull);
          await _verifyPaint(tester, selected, '${width}x$height-${scale}x-${mode.name}');
        }
      }
    });
  }
}
