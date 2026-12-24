// Staged attachments (images, inline videos, and downloadable file chips) for outgoing message draft cards.
// Imported only inside lazy MessageDraft.tsx so FIRST_SCREEN_BUDGET stays untouched.
import { Suspense, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { draftFileTypeBadge, humanImageSize, type DraftFileMeta, type DraftImageMeta } from "../../lib/feed-drafts";
import { lazyPage } from "../../lib/lazy-page";
import { useSignedURLs } from "../../lib/url-sign";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { ViewerImage } from "../chat/ImageViewer";

const LazyImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));
const EMPTY_URLS: readonly string[] = [];

export function DraftAttachments({
  cardId,
  images,
  files,
}: {
  cardId: string;
  images: DraftImageMeta[];
  files: DraftFileMeta[];
}) {
  const [previewIdx, setPreviewIdx] = useState<number | null>(null);
  const [brokenImages, setBrokenImages] = useState<Record<number, boolean>>({});
  const [brokenVideos, setBrokenVideos] = useState<Record<number, boolean>>({});

  useEffect(() => {
    setBrokenImages({});
    setBrokenVideos({});
    setPreviewIdx(null);
  }, [cardId]);

  const imageURLs = useMemo(() => (images.length > 0 ? images.map((img) => img.src) : EMPTY_URLS), [images]);
  const fileURLs = useMemo(() => (files.length > 0 ? files.map((f) => f.src) : EMPTY_URLS), [files]);
  const fileDownloadURLs = useMemo(() => (files.length > 0 ? files.map((f) => f.downloadSrc) : EMPTY_URLS), [files]);

  const signedImageURLs = useSignedURLs(imageURLs);
  const signedFileURLs = useSignedURLs(fileURLs);
  const signedDownloadURLs = useSignedURLs(fileDownloadURLs);

  const viewerImages = useMemo<ViewerImage[]>(
    () =>
      images.map((img, idx) => ({
        id: img.id || `${cardId}:${idx}`,
        src: signedImageURLs[idx] || img.src,
        mime: img.mime,
        name: img.name,
        label: img.name,
      })),
    [cardId, images, signedImageURLs],
  );

  const videos = useMemo(
    () => files.map((file, idx) => ({ file, idx })).filter(({ file }) => file.kind === "video"),
    [files],
  );
  const otherFiles = useMemo(
    () => files.map((file, idx) => ({ file, idx })).filter(({ file }) => file.kind !== "video"),
    [files],
  );

  if (images.length === 0 && files.length === 0) return null;

  return (
    <div className="flex flex-col gap-2">
      {images.length > 0 && (
        <div className="flex flex-wrap gap-2" data-testid="draft-images">
          {images.map((img, idx) => {
            const broken = !!brokenImages[idx];
            const signedSrc = signedImageURLs[idx];
            const meta = [
              img.width && img.height ? `${img.width}×${img.height}` : undefined,
              humanImageSize(img.size),
            ].filter(Boolean).join(" · ");
            return (
              <div key={img.id || `${idx}:${img.name}`} className="flex max-w-[200px] flex-col gap-1">
                <button
                  type="button"
                  data-testid="draft-image-thumb"
                  disabled={broken}
                  onClick={() => setPreviewIdx(idx)}
                  aria-label={t("assistant-task-actions.draft_image_preview", { name: img.name })}
                  className={cx(
                    "group relative overflow-hidden rounded-control border border-line bg-field text-left",
                    !broken && "cursor-zoom-in focus-visible:ring-2 focus-visible:ring-accent",
                  )}
                >
                  {broken ? (
                    <div className="flex h-24 w-36 flex-col items-center justify-center gap-1 px-2 text-center text-[11px] text-red" data-testid="draft-image-broken">
                      <Icon name="image" size={16} />
                      <span>{t("assistant-task-actions.draft_image_missing")}</span>
                    </div>
                  ) : signedSrc ? (
                    <img
                      src={signedSrc}
                      alt={img.name}
                      loading="lazy"
                      onError={() => setBrokenImages((prev) => ({ ...prev, [idx]: true }))}
                      className="block h-24 w-auto max-w-[198px] object-cover transition-transform duration-150 group-hover:scale-[1.02]"
                    />
                  ) : (
                    <div className="flex h-24 w-36 items-center justify-center text-ink-3" aria-hidden="true">
                      <Icon name="image" size={18} />
                    </div>
                  )}
                </button>
                <span className="truncate text-[11px] text-ink-2" title={meta ? `${img.name} (${meta})` : img.name}>
                  {img.name}{meta ? ` · ${meta}` : ""}
                </span>
              </div>
            );
          })}
        </div>
      )}

      {videos.length > 0 && (
        <div className="flex flex-col gap-2" data-testid="draft-videos">
          {videos.map(({ file, idx }) => {
            const broken = !!brokenVideos[idx];
            const signedSrc = signedFileURLs[idx];
            const downloadHref = signedDownloadURLs[idx] || signedSrc;
            const sizeLabel = humanImageSize(file.size);
            return (
              <div
                key={file.id || `${idx}:${file.name}`}
                data-testid="draft-video-item"
                className="flex flex-col overflow-hidden rounded-control border border-line bg-field"
              >
                {broken ? (
                  <div
                    className="flex h-28 flex-col items-center justify-center gap-1 px-3 text-center text-[12px] text-red"
                    data-testid="draft-video-broken"
                  >
                    <Icon name="video" size={18} />
                    <span>{t("assistant-task-actions.draft_video_missing")}</span>
                  </div>
                ) : signedSrc ? (
                  <video
                    data-testid="draft-video-player"
                    controls
                    playsInline
                    preload="metadata"
                    src={signedSrc}
                    aria-label={file.name}
                    onError={() => setBrokenVideos((prev) => ({ ...prev, [idx]: true }))}
                    className="block max-h-72 w-full bg-black/90 object-contain"
                  />
                ) : (
                  <div className="flex h-28 items-center justify-center text-ink-3" aria-hidden="true">
                    <Icon name="video" size={20} />
                  </div>
                )}
                <div className="flex items-center gap-2 border-t border-line px-2.5 py-1.5 text-[11.5px] text-ink-2">
                  <Icon name="video" size={13} className="shrink-0 text-ink-3" />
                  <span className="min-w-0 flex-1 truncate font-medium text-ink" title={file.name}>
                    {file.name}
                  </span>
                  {sizeLabel && <span className="shrink-0 text-ink-3">{sizeLabel}</span>}
                  {downloadHref && (
                    <a
                      data-testid="draft-video-download"
                      href={downloadHref}
                      target="_blank"
                      rel="noopener noreferrer"
                      download={file.name}
                      aria-label={t("assistant-task-actions.draft_file_open", { name: file.name })}
                      className="inline-flex shrink-0 items-center gap-1 rounded-control px-1.5 py-0.5 text-ink-2 hover:bg-hover hover:text-ink"
                    >
                      <Icon name="download" size={12} />
                    </a>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {otherFiles.length > 0 && (
        <div className="flex flex-wrap gap-2" data-testid="draft-files">
          {otherFiles.map(({ file, idx }) => {
            const downloadHref = signedDownloadURLs[idx] || signedFileURLs[idx];
            const sizeLabel = humanImageSize(file.size);
            const badge = draftFileTypeBadge(file.name, file.mime);
            return (
              <div
                key={file.id || `${idx}:${file.name}`}
                data-testid="draft-file-chip"
                className="flex max-w-full min-w-[180px] items-center gap-2 rounded-control border border-line bg-field px-2.5 py-2 text-[12px]"
              >
                <Icon name="paperclip" size={14} className="shrink-0 text-ink-3" />
                <div className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate font-medium text-ink" title={file.name}>
                    {file.name}
                  </span>
                  <span className="flex items-center gap-1.5 text-[11px] text-ink-3">
                    <span data-testid="draft-file-type" className="rounded bg-surface px-1 py-0.2 font-mono text-[10px] font-semibold text-ink-2">
                      {badge}
                    </span>
                    {sizeLabel && <span>{sizeLabel}</span>}
                  </span>
                </div>
                {downloadHref && (
                  <a
                    data-testid="draft-file-download"
                    href={downloadHref}
                    target="_blank"
                    rel="noopener noreferrer"
                    download={file.name}
                    aria-label={t("assistant-task-actions.draft_file_open", { name: file.name })}
                    className="inline-flex shrink-0 items-center justify-center rounded-control p-1 text-ink-2 hover:bg-hover hover:text-ink"
                  >
                    <Icon name="download" size={14} />
                  </a>
                )}
              </div>
            );
          })}
        </div>
      )}

      {previewIdx !== null && viewerImages.length > 0 && (
        <Suspense fallback={null}>
          <LazyImageViewer images={viewerImages} start={previewIdx} onClose={() => setPreviewIdx(null)} />
        </Suspense>
      )}
    </div>
  );
}
