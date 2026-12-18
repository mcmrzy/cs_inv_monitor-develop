import 'package:flutter/material.dart';
import 'package:inv_app/core/theme/app_theme.dart';

class DevicePowerButton extends StatelessWidget {
  const DevicePowerButton({
    super.key,
    required this.startLabel,
    required this.stopLabel,
    required this.turnOn,
    required this.onPressed,
    this.busy = false,
  });

  final String startLabel;
  final String stopLabel;
  final bool? turnOn;
  final VoidCallback? onPressed;
  final bool busy;

  @override
  Widget build(BuildContext context) {
    final zh = Localizations.localeOf(context).languageCode == 'zh';
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        _button(
          context,
          label: switch (turnOn) {
            true => startLabel,
            false => stopLabel,
            null => zh ? '开关机状态未知' : 'Power state unknown',
          },
          onPressed: busy || turnOn == null ? null : onPressed,
          stop: turnOn == false,
        ),
        if (busy) ...[
          const SizedBox(height: 14),
          const LinearProgressIndicator(),
          const SizedBox(height: 8),
          Text(
            zh ? '正在等待设备回执…' : 'Waiting for the device response…',
            style: Theme.of(context).textTheme.bodySmall,
          ),
        ],
      ],
    );
  }

  Widget _button(
    BuildContext context, {
    required String label,
    required VoidCallback? onPressed,
    required bool stop,
  }) {
    final error = Theme.of(context).colorScheme.error;
    return FilledButton(
      onPressed: onPressed,
      style: FilledButton.styleFrom(
        minimumSize: const Size(double.infinity, 124),
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 20),
        backgroundColor:
            stop ? error.withValues(alpha: 0.1) : AppColors.primary,
        foregroundColor: stop ? error : Colors.white,
        disabledBackgroundColor: AppColor.surfaceHover(context),
        disabledForegroundColor: AppColor.textHint(context),
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(18)),
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(
            stop ? Icons.power_off_rounded : Icons.power_settings_new_rounded,
            size: 36,
          ),
          const SizedBox(height: 10),
          Text(
            label,
            textAlign: TextAlign.center,
            style: Theme.of(context).textTheme.titleLarge?.copyWith(
                  fontWeight: FontWeight.w700,
                  color: onPressed == null
                      ? AppColor.textHint(context)
                      : stop
                          ? error
                          : Colors.white,
                ),
          ),
        ],
      ),
    );
  }
}
