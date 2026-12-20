import 'package:flutter/material.dart';

import 'fl_card.dart';

class ThemeModePicker extends StatelessWidget {
  const ThemeModePicker({super.key, required this.mode, required this.onChanged});

  final ThemeMode mode;
  final ValueChanged<ThemeMode> onChanged;

  static const _choices = [
    (ThemeMode.system, '跟随系统', Icons.brightness_auto_rounded),
    (ThemeMode.light, '浅色', Icons.light_mode_rounded),
    (ThemeMode.dark, '深色', Icons.dark_mode_rounded),
  ];
  static const _gap = 6.0;
  static const _icon = 18.0;
  static const _padding = 12.0;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final style = theme.textTheme.labelLarge!.copyWith(fontWeight: FontWeight.w600);
    return FlCard(
      padding: const EdgeInsets.all(_padding),
      child: LayoutBuilder(
        builder: (context, constraints) {
          // Each horizontal cell must fit the longest label at the actual scale.
          final text = TextPainter(
            text: TextSpan(text: _choices.first.$2, style: style),
            textDirection: Directionality.of(context),
            textScaler: MediaQuery.textScalerOf(context),
            locale: Localizations.maybeLocaleOf(context),
          )..layout();
          final minWidth = text.width.ceil() + _icon + _gap + 2 * _padding;
          text.dispose();
          final horizontal = constraints.maxWidth >=
              minWidth * _choices.length + _gap * (_choices.length - 1);
          final children = <Widget>[];
          for (final (value, label, icon) in _choices) {
            final selected = mode == value;
            final foreground = selected ? scheme.onPrimary : scheme.onSurfaceVariant;
            final tile = Semantics(
              key: ValueKey(value),
              checked: selected,
              inMutuallyExclusiveGroup: true,
              child: Material(
                color: selected ? scheme.primary : scheme.surface,
                borderRadius: BorderRadius.circular(12),
                clipBehavior: Clip.antiAlias,
                child: InkWell(
                  onTap: () {
                    if (!selected) onChanged(value);
                  },
                  child: Container(
                    constraints: const BoxConstraints(minHeight: 48),
                    padding: const EdgeInsets.symmetric(horizontal: _padding, vertical: 10),
                    child: Row(
                      mainAxisAlignment: MainAxisAlignment.center,
                      children: [
                        Icon(icon, size: _icon, color: foreground),
                        const SizedBox(width: _gap),
                        Flexible(
                          fit: horizontal ? FlexFit.loose : FlexFit.tight,
                          child: Text(label, style: style.copyWith(color: foreground)),
                        ),
                        if (!horizontal) ...[
                          const SizedBox(width: _gap),
                          Icon(
                            selected ? Icons.radio_button_checked : Icons.radio_button_unchecked,
                            size: 20,
                            color: foreground,
                          ),
                        ],
                      ],
                    ),
                  ),
                ),
              ),
            );
            if (children.isNotEmpty) {
              children.add(const SizedBox(width: _gap, height: _gap));
            }
            children.add(horizontal ? Expanded(child: tile) : tile);
          }
          return horizontal
              ? Row(children: children)
              : Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: children);
        },
      ),
    );
  }
}
