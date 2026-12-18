import { expect, test } from '@playwright/test'

test.use({ storageState: { cookies: [], origins: [] }, hasTouch: true, isMobile: true })

for (const [width, height, locale] of [[320, 568, 'en-US'], [390, 844, 'zh-CN'], [844, 390, 'zh-CN']] as const) {
  test.describe(`mobile authentication ${width}x${height}`, () => {
    test.use({ locale, viewport: { width, height } })
    test('keeps authentication forms, slider and submit actions within reach', async ({ page }) => {
      const svg = 'data:image/svg+xml;base64,' + Buffer.from(
        '<svg xmlns="http://www.w3.org/2000/svg" width="320" height="160"><rect width="320" height="160" fill="skyblue"/></svg>',
      ).toString('base64')
      await page.route('**/captcha/generate', route => route.fulfill({
        json: { code: 0, data: { challengeId: 'local-test', bgUrl: svg, puzzleUrl: svg } },
      }))
      await page.route('**/captcha/verify', route => route.fulfill({
        json: { code: 0, data: { verified: false } },
      }))
      await page.route('**/auth/**', route => route.abort())
      await page.goto('/login')
      await expect(page.locator('.login-mobile-logo')).toBeVisible()
      const checkLayout = async () => {
        await expect(page.locator('form button[type=submit]')).toBeVisible()
        expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(width)
        expect(await page.locator('form button,form input').evaluateAll(nodes =>
          nodes.every(node => node.getBoundingClientRect().right <= innerWidth + 1),
        )).toBe(true)
      }
      await checkLayout()
      await page.locator('.login-tabs button').last().click()
      await checkLayout()
      await page.locator('input[name=phone]').fill('13800000000')
      await page.locator('.ant-space-compact button').click()
      const image = page.locator('.slider-captcha-modal img').first()
      await expect(image).toBeVisible()
      // The opening zoom scales viewport coordinates while layout sizes stay fixed.
      await expect(page.locator('.slider-captcha-modal')).toHaveCSS('transform', 'none')
      await expect.poll(() => image.evaluate(node =>
        Math.abs(node.getBoundingClientRect().width - node.clientWidth),
      )).toBeLessThan(1)
      const box = await image.boundingBox()
      expect(box!.x + box!.width).toBeLessThanOrEqual(width)
      expect(box!.width).toBeLessThanOrEqual(320)
      // Half the slider travel must map to half the original 320 − 60 image range.
      const button = page.locator('.rc-slider-captcha-control-button')
      await button.click({ trial: true })
      const knob = (await button.boundingBox())!
      const rail = (await page.locator('.rc-slider-captcha-control').boundingBox())!
      const verify = page.waitForRequest('**/captcha/verify')
      const y = knob.y + knob.height / 2
      await page.mouse.move(knob.x + knob.width / 2, y)
      await page.mouse.down()
      await page.mouse.move(rail.x + rail.width / 2, y, { steps: 14 })
      await page.mouse.up()
      const body = (await verify).postDataJSON()
      expect(body.challengeId).toBe('local-test')
      expect(Math.abs(body.x - 130)).toBeLessThanOrEqual(2)
      await page.locator('.ant-modal-close').click()
      await page.locator('.login-tabs button').first().click()
      await page.locator('.login-options a').click()
      await checkLayout()
      await page.locator('form a').last().click()
      await page.locator('form a').last().click()
      await checkLayout()
      await page.setViewportSize({ width, height: 300 })
      await page.locator('input[type=password]').last().focus()
      const submit = page.locator('form button[type=submit]')
      await submit.scrollIntoViewIfNeeded()
      await expect(submit).toBeInViewport({ ratio: 1 })
    })
  })
}
