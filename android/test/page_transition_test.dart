import 'package:airclip/theme/airclip_page_route.dart';
import 'package:airclip/theme/airclip_theme.dart';
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';

const _viewport = Key('viewport');
const _parent = Key('parent');
const _child = Key('child');

// A transparent test page leaves the route surface exposed. Even a single
// pixel of the magenta parent leaking at the edge will change the RGBA data.
Future<void> _expectSurface(WidgetTester tester, Color surface) async {
  final boundary = tester.renderObject<RenderRepaintBoundary>(
    find.byKey(_viewport),
  );
  final image = await tester.runAsync(() => boundary.toImage());
  final data = await tester.runAsync(() => image!.toByteData());
  final width = image!.width;
  final height = image.height;
  image.dispose();
  expect(Size(width.toDouble(), height.toDouble()), tester.view.physicalSize);
  final rgba = (surface.toARGB32() << 8 & 0xffffffff) | 0xff;
  for (var offset = 0; offset < data!.lengthInBytes; offset += 4) {
    if (data.getUint32(offset) != rgba) {
      fail(
        'Unexpected pixel at (${offset ~/ 4 % width}, ${offset ~/ 4 ~/ width}): '
        'expected ${rgba.toRadixString(16)}, '
        'got ${data.getUint32(offset).toRadixString(16)}',
      );
    }
  }
}

void main() {
  for (final brightness in Brightness.values) {
    testWidgets('Opaque push survives resize in ${brightness.name} mode', (
      tester,
    ) async {
      tester.view.devicePixelRatio = 1;
      tester.view.physicalSize = const Size(340, 760);
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      final theme = AirClipTheme.build(Colors.indigo, brightness);
      await tester.pumpWidget(
        RepaintBoundary(
          key: _viewport,
          child: MaterialApp(
            debugShowCheckedModeBanner: false,
            theme: theme,
            home: const ColoredBox(key: _parent, color: Color(0xffff00ff)),
          ),
        ),
      );
      await tester.pump();
      await _expectSurface(tester, const Color(0xffff00ff));
      final parent = tester.element(find.byKey(_parent));
      final navigator = Navigator.of(parent);
      final route = AirClipPageRoute<void>(
        builder: (_) => const SizedBox.expand(key: _child),
      );
      navigator.push(route);
      await tester.pump();
      // Flutter lays out the incoming route offstage for hero discovery.
      // Sample the first onstage frame at exactly zero animation progress.
      await tester.pump();
      expect(route.animation!.value, 0);
      expect(route.opaque, isTrue);
      await _expectSurface(tester, theme.scaffoldBackgroundColor);
      await tester.pump(const Duration(milliseconds: 60));
      expect(tester.getTopLeft(find.byKey(_parent)), Offset.zero);
      expect(tester.getTopLeft(find.byKey(_child)).dx, greaterThan(0));
      await _expectSurface(tester, theme.scaffoldBackgroundColor);

      tester.view.physicalSize = const Size(760, 340);
      await tester.pump(const Duration(milliseconds: 60));
      expect(tester.getSize(find.byKey(_child)), tester.view.physicalSize);
      await _expectSurface(tester, theme.scaffoldBackgroundColor);
      await tester.pump(const Duration(milliseconds: 128));
      await _expectSurface(tester, theme.scaffoldBackgroundColor);
      await tester.pumpAndSettle();
      expect(find.byKey(_parent), findsNothing);
      expect(parent.mounted, isTrue);
      expect(tester.getTopLeft(find.byKey(_child)), Offset.zero);
      await _expectSurface(tester, theme.scaffoldBackgroundColor);

      navigator.pop();
      await tester.pumpAndSettle();
      expect(tester.element(find.byKey(_parent)), same(parent));
      await _expectSurface(tester, const Color(0xffff00ff));
      expect(find.byKey(_child, skipOffstage: false), findsNothing);
    });
  }
}
