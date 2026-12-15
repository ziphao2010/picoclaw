import { IconLoader2, IconPlugConnected, IconX } from "@tabler/icons-react"
import { useRef, useState } from "react"
import { useTranslation } from "react-i18next"

import {
  type ModelInfo,
  type TestModelInlineRequest,
  testModel,
  testModelInline,
} from "@/api/models"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

export interface TestInlineParams {
  provider: string
  model: string
  apiBase: string
  apiKey: string
  authMethod: string
  modelIndex?: number
  proxy?: string
  userAgent?: string
  customHeaders?: Record<string, string>
}

interface TestModelDialogProps {
  model: ModelInfo | null
  open: boolean
  onClose: () => void
  inlineParams?: TestInlineParams
}

interface TestResult {
  success: boolean
  latency_ms: number
  status: string
  error?: string
}

export function TestModelDialog({
  model,
  open,
  onClose,
  inlineParams,
}: TestModelDialogProps) {
  const { t } = useTranslation()
  const [pending, setPending] = useState<"probe" | "generate" | null>(null)
  const [lastAction, setLastAction] = useState<"probe" | "generate">("probe")
  const [result, setResult] = useState<TestResult | null>(null)
  const requestId = useRef(0)

  const handleTest = async (generate = false) => {
    const id = ++requestId.current
    setLastAction(generate ? "generate" : "probe")
    setPending(generate ? "generate" : "probe")
    setResult(null)
    try {
      let res: TestResult
      if (inlineParams) {
        const req: TestModelInlineRequest = {
          provider: inlineParams.provider,
          model: inlineParams.model,
          api_base: inlineParams.apiBase || undefined,
          api_key: inlineParams.apiKey || undefined,
          auth_method: inlineParams.authMethod || undefined,
          model_index: inlineParams.modelIndex,
          proxy: inlineParams.proxy || undefined,
          user_agent: inlineParams.userAgent || undefined,
          custom_headers: inlineParams.customHeaders,
          verify_generation: generate || undefined,
        }
        res = await testModelInline(req)
      } else if (model) {
        res = await testModel(model.index)
      } else {
        return
      }
      if (id === requestId.current) setResult(res)
    } catch (e) {
      if (id !== requestId.current) return
      setResult({
        success: false,
        latency_ms: 0,
        status: "error",
        error: e instanceof Error ? e.message : t("models.test.testFailed"),
      })
    } finally {
      if (id === requestId.current) setPending(null)
    }
  }

  const handleClose = () => {
    requestId.current += 1
    setPending(null)
    setResult(null)
    onClose()
  }

  // Display info: prefer inline params, fall back to saved model
  const displayModelName = inlineParams?.model || model?.model_name || ""
  const displayModel = inlineParams?.model || model?.model || ""
  const displayApiBase = inlineParams?.apiBase || model?.api_base || ""
  const canTest = !!(inlineParams || model)

  return (
    <Dialog open={open} onOpenChange={(v) => !v && handleClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <IconPlugConnected className="size-5" />
            {t("models.test.title")}
          </DialogTitle>
          <DialogDescription>{t("models.test.description")}</DialogDescription>
        </DialogHeader>

        {canTest && (
          <div className="space-y-3">
            <div className="bg-muted/50 rounded-lg p-3 text-sm">
              <div>
                <span className="text-muted-foreground">
                  {t("models.test.modelLabel")}{" "}
                </span>
                <span className="font-mono">{displayModelName}</span>
              </div>
              <div>
                <span className="text-muted-foreground">
                  {t("models.test.identifierLabel")}{" "}
                </span>
                <span className="font-mono">{displayModel}</span>
              </div>
              {displayApiBase && (
                <div>
                  <span className="text-muted-foreground">
                    {t("models.test.endpointLabel")}{" "}
                  </span>
                  <span className="font-mono text-xs">{displayApiBase}</span>
                </div>
              )}
            </div>

            {!pending && (
              <div className="space-y-2">
                <Button onClick={() => handleTest()} className="w-full">
                  <IconPlugConnected className="size-4" />
                  {t("models.test.testConnection")}
                </Button>
                {inlineParams?.provider === "openai-responses" && (
                  <>
                    <Button
                      variant="outline"
                      onClick={() => handleTest(true)}
                      className="w-full"
                      aria-describedby="verify-generation-hint"
                    >
                      {t("models.test.verifyGeneration")}
                    </Button>
                    <p
                      id="verify-generation-hint"
                      className="text-muted-foreground text-xs"
                    >
                      {t("models.test.verifyGenerationHint")}
                    </p>
                  </>
                )}
              </div>
            )}

            {pending && (
              <div
                role="status"
                aria-live="polite"
                className="text-muted-foreground flex items-center justify-center gap-2 py-6"
              >
                <IconLoader2 className="size-5 animate-spin" />
                <span>
                  {pending === "generate"
                    ? t("models.test.verifying")
                    : t("models.test.testing")}
                </span>
              </div>
            )}

            {result && (
              <div
                role="status"
                aria-live="polite"
                className={`rounded-lg p-4 text-sm ${
                  result.success
                    ? "bg-green-500/10 text-green-700 dark:text-green-400"
                    : "bg-destructive/10 text-destructive"
                }`}
              >
                {result.success ? (
                  <div className="space-y-1">
                    <div className="font-medium">
                      {t("models.test.success")}
                    </div>
                    <div className="text-xs opacity-80">
                      {t("models.test.responseTime", { ms: result.latency_ms })}
                    </div>
                  </div>
                ) : (
                  <div className="space-y-1">
                    <div className="flex items-center gap-1 font-medium">
                      <IconX className="size-4" />
                      {t("models.test.failed")}
                    </div>
                    <div className="text-xs opacity-80">
                      {result.error ||
                        t("models.test.status", { status: result.status })}
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>
        )}

        <DialogFooter>
          <Button variant="ghost" onClick={handleClose}>
            {t("common.cancel")}
          </Button>
          {result && (
            <Button
              variant="outline"
              onClick={() => handleTest(lastAction === "generate")}
            >
              {t("models.test.testAgain")}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
