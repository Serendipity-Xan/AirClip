import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

/// Data model for a single destination in [FlCapsuleNavBar].
class FlCapsuleNavItem {
  const FlCapsuleNavItem({
    required this.label,
    required this.icon,
    required this.selectedIcon,
    this.badgeCount = 0,
  });

  final String label;
  final IconData icon;
  final IconData selectedIcon;
  final int badgeCount;
}

/// FlClash-inspired floating frosted-glass capsule bottom navigation bar.
///
/// Designed to sit above content with `Scaffold(extendBody: true)` or inside a
/// bottom overlay `Stack`. Keeps a centered compact capsule (`maxWidth: 340`,
/// `height: 62`) so it stays refined and overflow-free across narrow (340–360dp)
/// and wide displays alike.
class FlCapsuleNavBar extends StatelessWidget {
  const FlCapsuleNavBar({
    super.key,
    required this.selectedIndex,
    required this.items,
    required this.onSelected,
    this.maxWidth = 340,
    this.height = 62,
  });

  final int selectedIndex;
  final List<FlCapsuleNavItem> items;
  final ValueChanged<int> onSelected;
  final double maxWidth;
  final double height;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    final capsuleBg = isDark
        ? Color.alphaBlend(
            scheme.primary.withValues(alpha: 0.05),
            scheme.surfaceContainerHigh,
          ).withValues(alpha: 0.96)
        : Color.alphaBlend(
            scheme.surfaceContainerLowest.withValues(alpha: 0.94),
            Colors.white,
          ).withValues(alpha: 0.96);

    final borderColor = scheme.outlineVariant.withValues(
      alpha: isDark ? 0.50 : 0.72,
    );

    return RepaintBoundary(
      child: SafeArea(
        top: false,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(20, 0, 20, 12),
          child: Center(
            heightFactor: 1.0,
            child: ConstrainedBox(
              constraints: BoxConstraints(maxWidth: maxWidth),
              child: Container(
                height: height,
                padding: const EdgeInsets.all(6),
                decoration: BoxDecoration(
                  color: capsuleBg,
                  borderRadius: BorderRadius.circular(999),
                  border: Border.all(color: borderColor, width: 1),
                  boxShadow: [
                    BoxShadow(
                      color: Colors.black.withValues(
                        alpha: isDark ? 0.36 : 0.09,
                      ),
                      blurRadius: 18,
                      offset: const Offset(0, 6),
                      spreadRadius: -2,
                    ),
                  ],
                ),
                child: Row(
                  children: [
                    for (var i = 0; i < items.length; i++)
                      Expanded(
                        child: _FlCapsuleItemTile(
                          item: items[i],
                          selected: i == selectedIndex,
                          onTap: () {
                            HapticFeedback.selectionClick();
                            onSelected(i);
                          },
                        ),
                      ),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _FlCapsuleItemTile extends StatelessWidget {
  const _FlCapsuleItemTile({
    required this.item,
    required this.selected,
    required this.onTap,
  });

  final FlCapsuleNavItem item;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    final activeBg = isDark
        ? scheme.primary.withValues(alpha: 0.22)
        : scheme.primaryContainer;
    final activeBorder = scheme.primary.withValues(alpha: isDark ? 0.30 : 0.16);
    final activeFg = isDark ? scheme.primary : scheme.onPrimaryContainer;
    final inactiveFg = scheme.onSurfaceVariant.withValues(alpha: 0.85);

    return Semantics(
      selected: selected,
      button: true,
      label: item.label,
      child: Material(
        color: Colors.transparent,
        borderRadius: BorderRadius.circular(999),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: onTap,
          borderRadius: BorderRadius.circular(999),
          splashColor: scheme.primary.withValues(alpha: 0.08),
          highlightColor: scheme.primary.withValues(alpha: 0.05),
          child: AnimatedContainer(
            duration: const Duration(milliseconds: 240),
            curve: Curves.easeOutCubic,
            height: double.infinity,
            padding: const EdgeInsets.symmetric(horizontal: 8),
            decoration: BoxDecoration(
              color: selected ? activeBg : Colors.transparent,
              borderRadius: BorderRadius.circular(999),
              border: Border.all(
                color: selected ? activeBorder : Colors.transparent,
                width: 1,
              ),
            ),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.center,
              mainAxisSize: MainAxisSize.min,
              children: [
                Stack(
                  clipBehavior: Clip.none,
                  children: [
                    AnimatedScale(
                      scale: selected ? 1.04 : 1.0,
                      duration: const Duration(milliseconds: 220),
                      curve: Curves.easeOutCubic,
                      child: Icon(
                        selected ? item.selectedIcon : item.icon,
                        size: 20,
                        color: selected ? activeFg : inactiveFg,
                      ),
                    ),
                    if (item.badgeCount > 0)
                      Positioned(
                        right: -9,
                        top: -7,
                        child: Badge.count(
                          count: item.badgeCount,

                          backgroundColor: scheme.primary,
                          textColor: scheme.onPrimary,
                        ),
                      ),
                  ],
                ),
                const SizedBox(width: 5),
                Flexible(
                  child: AnimatedDefaultTextStyle(
                    duration: const Duration(milliseconds: 220),
                    curve: Curves.easeOutCubic,
                    style: TextStyle(
                      fontSize: selected ? 13 : 12.5,
                      fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                      letterSpacing: -0.1,
                      color: selected ? activeFg : inactiveFg,
                    ),
                    child: Text(
                      item.label,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      softWrap: false,
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
