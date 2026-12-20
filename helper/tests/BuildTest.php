<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use PHPUnit\Framework\TestCase;
use SyncGoPhant\Helper\Sgp;

final class BuildTest extends TestCase
{
    public function testBuildsOneValidFileWithClassesFirst(): void
    {
        $out = sys_get_temp_dir() . '/sgp-build-' . bin2hex(random_bytes(4)) . '.php';
        try {
            exec(escapeshellarg(PHP_BINARY) . ' ' . escapeshellarg(__DIR__ . '/../build.php') . ' ' . escapeshellarg($out) . ' 2>&1', $lines, $rc);
            self::assertSame(0, $rc, implode("\n", $lines));
            exec(escapeshellarg(PHP_BINARY) . ' -l ' . escapeshellarg($out) . ' 2>&1', $lines, $rc);
            self::assertSame(0, $rc, implode("\n", $lines));

            $src = (string) file_get_contents($out);
            self::assertStringStartsWith('<?php', $src);
            self::assertStringContainsString("public const VERSION = '" . Sgp::VERSION . "';", $src);
            $classes = strpos($src, 'namespace SyncGoPhant\\Helper {');
            $bootstrap = strpos($src, "namespace {\n");
            $config = strpos($src, "//SGP_CONFIG_BEGIN\n");
            self::assertNotFalse($classes);
            self::assertNotFalse($bootstrap);
            self::assertNotFalse($config);
            self::assertLessThan($bootstrap, $classes, 'classes come first');
            self::assertGreaterThan($bootstrap, $config, 'the config is part of the bootstrap');
            self::assertStringContainsString("//SGP_CONFIG_END\n", $src);
            self::assertLessThan(
                strpos($src, 'final class DeleteOp implements Operation'),
                strpos($src, 'interface Operation'),
                'interfaces are declared before their implementations'
            );
        } finally {
            @unlink($out);
        }
    }
}
