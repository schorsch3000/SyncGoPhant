<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use PHPUnit\Framework\TestCase;
use SyncGoPhant\Helper\App;
use SyncGoPhant\Helper\Env;
use SyncGoPhant\Helper\HelperError;
use SyncGoPhant\Helper\Sgp;

final class MiscTest extends TestCase
{
    public function testIniBytes(): void
    {
        self::assertSame(8 * 1024 * 1024, Env::iniBytes('8M'));
        self::assertSame(2 * 1024 * 1024 * 1024, Env::iniBytes('2g'));
        self::assertSame(512 * 1024, Env::iniBytes('512K'));
        self::assertSame(-1, Env::iniBytes('-1'));
        self::assertSame(0, Env::iniBytes(''));
    }

    public function testMatchingVersionPasses(): void
    {
        App::checkVersion(Sgp::VERSION);
        $this->addToAssertionCount(1);
    }

    /**
     * @return iterable<array{string, string}>
     */
    public static function mismatches(): iterable
    {
        yield 'unversioned client' => ['', 'before 0.4.0'];
        yield 'older client' => ['0.0.1', 'update sgp'];
        yield 'newer client' => ['99.0.0', 'run sgp helper update'];
    }

    /**
     * @dataProvider mismatches
     */
    public function testVersionMismatch(string $client, string $hint): void
    {
        try {
            App::checkVersion($client);
            self::fail('no error');
        } catch (HelperError $e) {
            self::assertSame('version', $e->codeName);
            self::assertStringContainsString($hint, $e->getMessage());
        }
    }
}
