import 'package:flutter/material.dart';

class AccentPreset {
  const AccentPreset({required this.name, required this.color});

  final String name;
  final Color color;
}

class AirClipTheme {
  AirClipTheme._();

  static const List<AccentPreset> accentPresets = [
    AccentPreset(name: '靛青蓝', color: Color(0xFF4F6BED)),
    AccentPreset(name: '极光紫', color: Color(0xFF7C5CFC)),
    AccentPreset(name: '青碧色', color: Color(0xFF0D9488)),
    AccentPreset(name: '翡翠绿', color: Color(0xFF10B981)),
    AccentPreset(name: '玫瑰红', color: Color(0xFFE11D48)),
    AccentPreset(name: '琥珀橙', color: Color(0xFFD97706)),
  ];

  // Semantic status colors (vibrant yet refined for both Light & Dark M3 surfaces)
  static const Color lanGreen = Color(0xFF10B981);
  static const Color p2pTeal = Color(0xFF0891B2);
  static const Color relayBlue = Color(0xFF3B82F6);
  static const Color offlineAmber = Color(0xFFF59E0B);
  static const Color errorRed = Color(0xFFEF4444);
  static const Color clipboardPurple = Color(0xFF7C5CFC);

  // Cache built ThemeData by (seedColor, brightness) so MaterialApp receives an
  // identical reference across unrelated setState() calls, preventing expensive
  // ColorScheme.fromSeed recalculation and spurious AnimatedTheme rebuilds.
  static final Map<String, ThemeData> _themeCache = <String, ThemeData>{};

  static ThemeData build(Color seedColor, Brightness brightness) {
    final cacheKey = '${seedColor.toARGB32()}:${brightness.name}';
    final cached = _themeCache[cacheKey];
    if (cached != null) return cached;

    final scheme = ColorScheme.fromSeed(
      seedColor: seedColor,
      brightness: brightness,
    );

    final isDark = brightness == Brightness.dark;
    final scaffoldBg = isDark ? scheme.surface : scheme.surfaceContainerLowest;

    final theme = ThemeData(
      useMaterial3: true,
      brightness: brightness,
      colorScheme: scheme,
      scaffoldBackgroundColor: scaffoldBg,
      pageTransitionsTheme: const PageTransitionsTheme(
        builders: {
          TargetPlatform.android: CupertinoPageTransitionsBuilder(),
          TargetPlatform.iOS: CupertinoPageTransitionsBuilder(),
        },
      ),
      appBarTheme: AppBarTheme(
        backgroundColor: Colors.transparent,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
        scrolledUnderElevation: 0,
        centerTitle: false,
        titleTextStyle: TextStyle(
          fontSize: 22,
          fontWeight: FontWeight.w700,
          letterSpacing: -0.3,
          color: scheme.onSurface,
        ),
      ),
      cardTheme: CardThemeData(
        color: scheme.surfaceContainerLow,
        elevation: 0,
        margin: EdgeInsets.zero,
        shape: RoundedRectangleBorder(
          borderRadius: BorderRadius.circular(22),
          side: BorderSide(
            color: scheme.outlineVariant.withValues(alpha: isDark ? 0.45 : 0.6),
            width: 1,
          ),
        ),
      ),
      navigationBarTheme: NavigationBarThemeData(
        backgroundColor: scheme.surfaceContainerLow,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
        height: 70,
        indicatorColor: scheme.secondaryContainer,
        labelBehavior: NavigationDestinationLabelBehavior.alwaysShow,
        labelTextStyle: WidgetStateProperty.resolveWith((states) {
          final selected = states.contains(WidgetState.selected);
          return TextStyle(
            fontSize: 12,
            fontWeight: selected ? FontWeight.w600 : FontWeight.w500,
            color: selected ? scheme.onSurface : scheme.onSurfaceVariant,
          );
        }),
      ),
      inputDecorationTheme: InputDecorationTheme(
        filled: true,
        fillColor: scheme.surfaceContainerHighest.withValues(alpha: 0.45),
        contentPadding: const EdgeInsets.symmetric(
          horizontal: 16,
          vertical: 14,
        ),
        border: OutlineInputBorder(
          borderRadius: BorderRadius.circular(16),
          borderSide: BorderSide(
            color: scheme.outlineVariant.withValues(alpha: 0.5),
          ),
        ),
        enabledBorder: OutlineInputBorder(
          borderRadius: BorderRadius.circular(16),
          borderSide: BorderSide(
            color: scheme.outlineVariant.withValues(alpha: 0.5),
          ),
        ),
        focusedBorder: OutlineInputBorder(
          borderRadius: BorderRadius.circular(16),
          borderSide: BorderSide(color: scheme.primary, width: 1.6),
        ),
      ),
      filledButtonTheme: FilledButtonThemeData(
        style: FilledButton.styleFrom(
          elevation: 0,
          padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 13),
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(16),
          ),
          textStyle: const TextStyle(
            fontSize: 14.5,
            fontWeight: FontWeight.w600,
          ),
        ),
      ),
      outlinedButtonTheme: OutlinedButtonThemeData(
        style: OutlinedButton.styleFrom(
          padding: const EdgeInsets.symmetric(horizontal: 18, vertical: 12),
          shape: RoundedRectangleBorder(
            borderRadius: BorderRadius.circular(16),
          ),
          side: BorderSide(color: scheme.outlineVariant),
          textStyle: const TextStyle(fontSize: 14, fontWeight: FontWeight.w600),
        ),
      ),
      snackBarTheme: SnackBarThemeData(
        behavior: SnackBarBehavior.floating,
        backgroundColor: scheme.primaryContainer,
        contentTextStyle: TextStyle(color: scheme.onPrimaryContainer),
        actionTextColor: scheme.primary,
        insetPadding: const EdgeInsets.fromLTRB(16, 8, 16, 100),
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
      ),
      dialogTheme: DialogThemeData(
        backgroundColor: scheme.surfaceContainerHigh,
        surfaceTintColor: Colors.transparent,
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
      ),
    );
    _themeCache[cacheKey] = theme;
    return theme;
  }
}
