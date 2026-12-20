<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use SyncGoPhant\Helper\HelperError;
use SyncGoPhant\Helper\Paths;

final class PathsTest extends TempDirTestCase
{
    /**
     * @return iterable<array{string}>
     */
    public static function badPaths(): iterable
    {
        foreach (['/abs', 'a/', 'a//b', '../x', 'a/../b', './a', "a\0b", 'a\\b'] as $p) {
            yield [$p];
        }
    }

    /**
     * @dataProvider badPaths
     */
    public function testRejectsBadPaths(string $rel): void
    {
        $this->expectException(HelperError::class);
        (new Paths($this->config()))->check($rel);
    }

    public function testDataDirIsCreatedAndGuarded(): void
    {
        $paths = new Paths($this->config());
        self::assertSame($this->dir . '/.sgp-data', $paths->data);
        self::assertFileExists($paths->data . '/index.php');
        self::assertFileExists($paths->data . '/.htaccess');
        self::assertTrue($paths->isReserved($paths->data . '/keys.php'));
        self::assertTrue($paths->isReserved($this->dir . '/sgp.php'));
        self::assertTrue($paths->isReserved($this->dir . '/sgp.php.bak'));
        self::assertTrue($paths->isReserved($this->dir . '/sgp.new-abc.php'));
        self::assertFalse($paths->isReserved($this->dir . '/index.php'));
    }

    public function testSafeRefusesSymlinkedParents(): void
    {
        mkdir($this->dir . '/real');
        symlink($this->dir . '/real', $this->dir . '/link');
        $paths = new Paths($this->config());
        $this->expectException(HelperError::class);
        $this->expectExceptionMessage('symlink');
        $paths->safe('link/file.txt');
    }

    public function testSafeAllowsReplacingALinkItself(): void
    {
        symlink('anywhere', $this->dir . '/link');
        self::assertSame($this->dir . '/link', (new Paths($this->config()))->safe('link'));
    }

    public function testSafeRefusesReservedPaths(): void
    {
        $this->expectException(HelperError::class);
        (new Paths($this->config()))->safe('sgp.php');
    }

    public function testMkdirs(): void
    {
        $paths = new Paths($this->config());
        $paths->mkdirs('a/b/c');
        self::assertDirectoryExists($this->dir . '/a/b/c');
        $this->write('f', 'x');
        $this->expectException(HelperError::class);
        $paths->mkdirs('f/g');
    }
}
