const size = 256;

/** Cuts a square from the middle of a picture and makes it small: a PNG in
 * base64, as Core takes it. Returns nothing if the browser can't read the file. */
export async function shrinkPicture(file: File) {
  const picture = await createImageBitmap(file).catch(() => undefined);
  if (!picture) return;
  const side = Math.min(picture.width, picture.height);
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = size;
  const context = canvas.getContext("2d")!;
  context.imageSmoothingQuality = "high";
  context.drawImage(
    picture,
    (picture.width - side) / 2,
    (picture.height - side) / 2,
    side,
    side,
    0,
    0,
    size,
    size,
  );
  picture.close();
  return canvas.toDataURL("image/png").split(",")[1];
}
